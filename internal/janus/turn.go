package janus

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultCoreConfig is the Janus core configuration used by the AIO image
// (janus --config=/etc/janus/janus.jcfg).
const DefaultCoreConfig = "/etc/janus/janus.jcfg"

// turnMarker ends every line hpb-live writes into the nat block.
const turnMarker = "# hpb-live"

// TURNSettings is a static TURN server for Janus' own relay candidates.
type TURNSettings struct {
	Server string // host name or IP
	Port   int
	Type   string // udp, tcp or tls
	User   string
	Pwd    string
}

// TURNState describes the TURN configuration found in a janus.jcfg.
type TURNState struct {
	Configured bool         // turn_server is set
	Managed    bool         // written by hpb-live
	REST       bool         // turn_rest_api is set
	Settings   TURNSettings // current values (Pwd included; never log it)
}

var (
	reNatStart = regexp.MustCompile(`(?m)^nat:[ \t]*\{[ \t]*$`)
	reBlockEnd = regexp.MustCompile(`(?m)^\}[ \t]*$`)
)

func keyLine(key string, commented bool) *regexp.Regexp {
	prefix := `[ \t]*`
	if commented {
		prefix = `[ \t]*#[ \t]*`
	}
	return regexp.MustCompile(`(?m)^` + prefix + regexp.QuoteMeta(key) + `[ \t]*=[ \t]*(.*)$`)
}

// natBlock returns the byte offsets of the nat block body (between the
// opening line and the closing brace).
func natBlock(text string) (start, end int, ok bool) {
	loc := reNatStart.FindStringIndex(text)
	if loc == nil {
		return 0, 0, false
	}
	body := loc[1]
	e := reBlockEnd.FindStringIndex(text[body:])
	if e == nil {
		return 0, 0, false
	}
	return body, body + e[0], true
}

// value parses a libconfig value: "quoted" string or bare token, with an
// optional trailing comment.
func value(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, `"`) {
		if i := strings.Index(raw[1:], `"`); i >= 0 {
			return raw[1 : i+1]
		}
		return strings.Trim(raw, `"`)
	}
	if i := strings.IndexAny(raw, "#;"); i >= 0 {
		raw = raw[:i]
	}
	return strings.TrimSpace(raw)
}

// InspectTURN reads the TURN settings of the nat block.
func InspectTURN(text string) TURNState {
	var st TURNState
	s, e, ok := natBlock(text)
	if !ok {
		return st
	}
	nat := text[s:e]
	get := func(key string) (string, bool) {
		m := keyLine(key, false).FindStringSubmatch(nat)
		if m == nil {
			return "", false
		}
		return value(m[1]), strings.Contains(m[0], turnMarker)
	}
	server, managed := get("turn_server")
	st.Configured = server != ""
	st.Managed = st.Configured && managed
	st.Settings.Server = server
	if p, _ := get("turn_port"); p != "" {
		st.Settings.Port, _ = strconv.Atoi(p)
	}
	st.Settings.Type, _ = get("turn_type")
	st.Settings.User, _ = get("turn_user")
	st.Settings.Pwd, _ = get("turn_pwd")
	if r, _ := get("turn_rest_api"); r != "" {
		st.REST = true
	}
	return st
}

// Validate checks settings before they are written.
func (t TURNSettings) Validate() error {
	if t.Server == "" {
		return fmt.Errorf("no TURN server")
	}
	if t.Port < 1 || t.Port > 65535 {
		return fmt.Errorf("invalid TURN port %d", t.Port)
	}
	switch t.Type {
	case "udp", "tcp", "tls":
	default:
		return fmt.Errorf("invalid TURN type %q (udp, tcp or tls)", t.Type)
	}
	for _, v := range []string{t.Server, t.User, t.Pwd} {
		if strings.ContainsAny(v, "\"\\\n\r") {
			return fmt.Errorf("TURN settings must not contain quotes, backslashes or line breaks")
		}
	}
	if strings.ContainsAny(t.Server, " /:") {
		return fmt.Errorf("TURN server must be a host name or IPv4 address, without scheme or port")
	}
	return nil
}

// PatchTURN writes the TURN settings into the nat block. Existing (also
// commented) turn_* lines are replaced in place, missing ones are added at the
// end of the block. ignore_unreachable_ice_server is enabled so that Janus
// still starts when the TURN server cannot be resolved at that moment.
// A TURN server configured by someone else, or a TURN REST API, is not
// touched.
func PatchTURN(text string, t TURNSettings) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	cur := InspectTURN(text)
	if cur.Configured && !cur.Managed {
		return "", fmt.Errorf("janus.jcfg already configures a TURN server (not written by hpb-live); not changing it")
	}
	if cur.REST {
		return "", fmt.Errorf("janus.jcfg uses a TURN REST API; not changing it")
	}
	if _, _, ok := natBlock(text); !ok {
		return "", fmt.Errorf("no nat block found in janus.jcfg")
	}
	set := []struct{ key, val string }{
		{"turn_server", strconv.Quote(t.Server)},
		{"turn_port", strconv.Itoa(t.Port)},
		{"turn_type", strconv.Quote(t.Type)},
		{"turn_user", strconv.Quote(t.User)},
		{"turn_pwd", strconv.Quote(t.Pwd)},
		{"ignore_unreachable_ice_server", "true"},
	}
	for _, kv := range set {
		line := "\t" + kv.key + " = " + kv.val + "\t" + turnMarker
		s, e, _ := natBlock(text)
		nat := text[s:e]
		if loc := keyLine(kv.key, false).FindStringIndex(nat); loc != nil {
			nat = nat[:loc[0]] + line + nat[loc[1]:]
		} else if loc := keyLine(kv.key, true).FindStringIndex(nat); loc != nil {
			nat = nat[:loc[0]] + line + nat[loc[1]:]
		} else {
			if !strings.HasSuffix(nat, "\n") {
				nat += "\n"
			}
			nat += line + "\n"
		}
		text = text[:s] + nat + text[e:]
	}
	got := InspectTURN(text)
	if !got.Managed || got.Settings != t {
		return "", fmt.Errorf("TURN patch verification failed")
	}
	return text, nil
}

// TURNCredentials derives time-limited credentials for TURN servers using a
// shared secret (coturn use-auth-secret, eturnal secret):
// user = "<expiry unix time>:<label>", pwd = base64(HMAC-SHA1(secret, user)).
func TURNCredentials(secret, label string, expiry time.Time) (user, pwd string) {
	user = strconv.FormatInt(expiry.Unix(), 10) + ":" + label
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(user))
	return user, base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// TURNExpiry returns the expiry encoded in a shared-secret TURN user name.
func TURNExpiry(user string) (time.Time, bool) {
	ts, _, ok := strings.Cut(user, ":")
	if !ok {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}

// TURNCredentialsMatch reports whether pwd was derived from secret for user.
func TURNCredentialsMatch(secret, user, pwd string) bool {
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(user))
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(pwd))
}
