// Package imagefetch downloads a bounded image over HTTPS for outgoing
// messages. It refuses non-HTTPS URLs, URLs with credentials, and any
// destination that resolves to a non-public address.
package imagefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Fetcher downloads the bytes at rawURL, failing when they exceed limit.
type Fetcher func(ctx context.Context, rawURL string, limit int64) ([]byte, error)

const (
	timeout      = 20 * time.Second
	maxRedirects = 3
)

// ValidateURL accepts only https URLs with a host, no credentials and no
// fragment games.
func ValidateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("image_url must be a plain https URL")
	}
	if p := u.Port(); p != "" && p != "443" {
		return nil, errors.New("image_url must use the default https port")
	}
	return u, nil
}

// PublicAddr reports whether ip is a globally routable unicast address.
func PublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() && !ip.IsMulticast() && !ip.IsUnspecified() &&
		!netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

func newClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// Control runs after DNS resolution, on the exact address dialed, so a
		// hostname cannot be rebound to a private address.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !PublicAddr(ap.Addr()) {
				return errors.New("image_url resolves to a non-public address")
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			DisableKeepAlives:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" || req.URL.User != nil {
				return errors.New("redirect to a non-https URL refused")
			}
			return nil
		},
	}
}

// Fetch is the production Fetcher.
func Fetch(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	u, err := ValidateURL(rawURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("invalid image_url")
	}
	req.Header.Set("User-Agent", "whatsapp-mcp-image-fetch")
	resp, err := newClient().Do(req)
	if err != nil {
		return nil, errors.New("could not download image_url")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("image_url returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, errors.New("image exceeds the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, errors.New("could not read image_url")
	}
	if int64(len(data)) > limit {
		return nil, errors.New("image exceeds the size limit")
	}
	return data, nil
}
