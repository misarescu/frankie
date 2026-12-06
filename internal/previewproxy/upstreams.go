package previewproxy

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Where the proxy may connect (M20.1, D263). A preview's upstream comes from a
// preview stage's config, which a change request can reach, and the proxy runs
// inside the control plane's pod. Two checks keep it from being a way to reach
// what the pod can: the upstream's host must match an administrator's list of
// host patterns (previews.upstreams), and the address a name resolves to is
// checked when the connection is made, not before, so a name that resolves to
// the pod itself or to the node's metadata service is refused.

var upstreamGlobRE = regexp.MustCompile(`^[a-z0-9*]([a-z0-9*.-]*[a-z0-9*])?$`)

// ValidateUpstreamGlobs checks previews.upstreams: host patterns in lower case,
// letters, digits, hyphens and dots, with `*` standing for any run of
// characters (so `*.svc.cluster.local` also covers `a.b.svc.cluster.local`).
// An empty list is valid and allows none.
func ValidateUpstreamGlobs(globs []string) ([]string, error) {
	out := make([]string, 0, len(globs))
	for _, g := range globs {
		g = strings.ToLower(strings.TrimSpace(g))
		switch {
		case g == "":
			return nil, errors.New("previewproxy: previews.upstreams has an empty entry")
		case !upstreamGlobRE.MatchString(g) || strings.Contains(g, ".."):
			return nil, fmt.Errorf("previewproxy: previews.upstreams entry %q must be a host name pattern such as *.svc.cluster.local, with no scheme, port or path", g)
		}
		out = append(out, g)
	}
	return out, nil
}

// UpstreamAllowed reports whether host matches one of the patterns. An empty
// list allows nothing.
func UpstreamAllowed(globs []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, g := range globs {
		if ok, err := path.Match(g, host); err == nil && ok {
			return true
		}
	}
	return false
}

// blockedAddr is an address the proxy never connects to: this machine, the
// link-local range (the node's metadata service at 169.254.169.254), the
// unspecified address and multicast.
func blockedAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

// refuseBlockedAddr is a net.Dialer Control: it runs with the address a name
// resolved to, just before the connection is made.
func refuseBlockedAddr(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("previewproxy: upstream address %q: %w", address, err)
	}
	if blockedAddr(ap.Addr()) {
		return fmt.Errorf("previewproxy: upstream address %s is not allowed", ap.Addr())
	}
	return nil
}

// newTransport is the transport to upstreams: the default one, with no proxy
// from the environment and, unless allowLocal, the address guard.
func newTransport(allowLocal bool) http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if !allowLocal {
		d.Control = refuseBlockedAddr
	}
	t.DialContext = d.DialContext
	return t
}
