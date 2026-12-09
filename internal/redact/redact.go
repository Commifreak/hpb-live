// Package redact removes sensitive values (IP addresses, host names, tokens,
// secrets, SDPs, DTLS fingerprints, ICE credentials) from debug output.
//
// Replacements are stable within one Redactor instance, so relationships
// between values (e.g. "the same client IP shows up in two handles") stay
// visible in a debug bundle without revealing the actual value.
package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"sync"
)

var (
	reIPv4 = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	// Loose IPv6 matcher; every match is validated with netip before replacing.
	reIPv6 = regexp.MustCompile(`(?i)\[?\b(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}(?:%[0-9a-z]+)?\b\]?`)
	reURL  = regexp.MustCompile(`(?i)\b(https?|wss?)://([^/\s"'<>]+)`)
	// mDNS candidate host names (random UUIDs, harmless but noisy and unique).
	reMDNS = regexp.MustCompile(`(?i)\b[0-9a-f-]{36}\.local\b`)
	// Lines/fields that carry ICE credentials or fingerprints inside SDP-ish text.
	reICECred = regexp.MustCompile(`(?im)^(a=(?:ice-ufrag|ice-pwd|fingerprint|crypto):).*$`)
)

// Keys whose values are removed completely from JSON documents.
var dropKeys = map[string]bool{
	"sdps":                    true,
	"sdp":                     true,
	"jsep":                    true,
	"fingerprint":             true,
	"remote-fingerprint":      true,
	"remote-fingerprint-hash": true,
	"ufrag":                   true,
	"pwd":                     true,
	"admin_secret":            true,
	"apisecret":               true,
	"api_secret":              true,
	"secret":                  true,
	"token":                   true,
	"ticket":                  true,
	"password":                true,
	"hashkey":                 true,
	"blockkey":                true,
	"internalsecret":          true,
	"msid":                    true,
}

// Redactor replaces sensitive values consistently.
type Redactor struct {
	mu      sync.Mutex
	seen    map[string]string
	counter map[string]int
	extra   []string // additional literal strings to replace (e.g. configured host names)
}

// New returns a Redactor. extra contains literal values that must always be
// replaced (for example host names taken from the configuration).
func New(extra ...string) *Redactor {
	r := &Redactor{seen: map[string]string{}, counter: map[string]int{}}
	for _, e := range extra {
		if e = strings.TrimSpace(e); e != "" && !isLoopbackHost(e) {
			r.extra = append(r.extra, e)
		}
	}
	return r
}

func (r *Redactor) token(kind, value string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := kind + "|" + value
	if t, ok := r.seen[key]; ok {
		return t
	}
	r.counter[kind]++
	t := fmt.Sprintf("<%s#%d>", kind, r.counter[kind])
	r.seen[key] = t
	return t
}

// IP returns a stable placeholder for an IP address. Loopback and unspecified
// addresses are kept because they carry no information about a deployment.
func (r *Redactor) IP(s string) string {
	addr, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return s
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() {
		return s
	}
	kind := "ip4"
	if addr.Is6() {
		kind = "ip6"
	}
	switch {
	case addr.IsPrivate():
		kind += "-private"
	case addr.IsLinkLocalUnicast():
		kind += "-linklocal"
	default:
		kind += "-public"
	}
	return r.token(kind, addr.String())
}

// Host returns a placeholder for a host name or host:port.
func (r *Redactor) Host(hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, ""
	}
	var out string
	if isLoopbackHost(host) {
		out = host
	} else if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		out = r.IP(host)
	} else {
		out = r.token("host", strings.ToLower(host))
	}
	if port != "" {
		return out + ":" + port
	}
	return out
}

// Opaque returns a short stable placeholder for identifiers such as room
// tokens or session ids.
func (r *Redactor) Opaque(kind, value string) string {
	if value == "" {
		return value
	}
	return r.token(kind, value)
}

// String redacts free-form text.
func (r *Redactor) String(s string) string {
	if s == "" {
		return s
	}
	for _, e := range r.extra {
		if strings.Contains(s, e) {
			s = strings.ReplaceAll(s, e, r.Host(e))
		}
	}
	s = reICECred.ReplaceAllString(s, "$1<redacted>")
	s = reURL.ReplaceAllStringFunc(s, func(m string) string {
		sub := reURL.FindStringSubmatch(m)
		return sub[1] + "://" + r.Host(sub[2])
	})
	s = reMDNS.ReplaceAllString(s, "<mdns>.local")
	s = reIPv4.ReplaceAllStringFunc(s, func(m string) string {
		if _, err := netip.ParseAddr(m); err != nil {
			return m
		}
		return r.IP(m)
	})
	s = reIPv6.ReplaceAllStringFunc(s, func(m string) string {
		trimmed := strings.Trim(m, "[]")
		if i := strings.IndexByte(trimmed, '%'); i >= 0 {
			trimmed = trimmed[:i]
		}
		if !strings.Contains(trimmed, ":") || strings.Count(trimmed, ":") < 2 {
			return m
		}
		if _, err := netip.ParseAddr(trimmed); err != nil {
			return m
		}
		return r.IP(trimmed)
	})
	return s
}

// Value redacts a decoded JSON value (maps, slices, strings) recursively.
func (r *Redactor) Value(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if dropKeys[strings.ToLower(k)] {
				out[k] = "<redacted>"
				continue
			}
			out[k] = r.Value(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = r.Value(val)
		}
		return out
	case string:
		return r.String(t)
	default:
		return v
	}
}

// JSON redacts a raw JSON document. Invalid JSON is redacted as text.
func (r *Redactor) JSON(raw []byte) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return r.String(string(raw))
	}
	return r.Value(v)
}

// PrometheusText redacts Prometheus exposition text: label values named
// room/backend/url/host/address are replaced (host and address as bare host
// names, e.g. signaling_http_client_pool_connections{host="cloud.example.com"}),
// everything else goes through String.
func (r *Redactor) PrometheusText(text string) string {
	reLabel := regexp.MustCompile(`(room|backend|url|host|address)="([^"]*)"`)
	text = reLabel.ReplaceAllStringFunc(text, func(m string) string {
		sub := reLabel.FindStringSubmatch(m)
		switch sub[1] {
		case "room":
			return sub[1] + `="` + r.Opaque("room", sub[2]) + `"`
		case "host", "address":
			if sub[2] == "" {
				return m
			}
			return sub[1] + `="` + r.Host(sub[2]) + `"`
		default:
			return sub[1] + `="` + r.String(sub[2]) + `"`
		}
	})
	return r.String(text)
}

// ShortHash returns a short, salted, non-reversible identifier. It is used for
// values shown in the UI (room tokens, session ids) rather than debug output.
func ShortHash(salt []byte, value string) string {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))[:6]
}

func isLoopbackHost(h string) bool {
	h = strings.Trim(strings.ToLower(h), "[]")
	if h == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.IsLoopback() || addr.IsUnspecified()
	}
	return false
}
