package janus

import (
	"fmt"
	"regexp"
	"strings"
)

// ConfigFile is the path of the WebSockets transport configuration inside
// the AIO Talk container.
const ConfigFile = "/etc/janus/janus.transport.websockets.jcfg"

// PatchMarker is added to a configuration patched by hpb-live.
const PatchMarker = "# Patched by hpb-live: Janus Admin API enabled on 127.0.0.1 only (admin_ws, admin_ws_ip, admin_ws_acl)."

var (
	reAdminWS       = regexp.MustCompile(`(?m)^([ \t]*)admin_ws[ \t]*=[ \t]*(true|false)\b.*$`)
	reAdminWSIP     = regexp.MustCompile(`(?m)^[ \t]*admin_ws_ip[ \t]*=[ \t]*"([^"]*)".*$`)
	reAdminWSIPC    = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*admin_ws_ip[ \t]*=.*$`)
	reAdminWSACL    = regexp.MustCompile(`(?m)^[ \t]*admin_ws_acl[ \t]*=.*$`)
	reAdminWSACLC   = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*admin_ws_acl[ \t]*=.*$`)
	reAdminWSEnable = regexp.MustCompile(`(?m)^[ \t]*admin_ws[ \t]*=[ \t]*true\b`)
)

// ConfigState describes a websockets transport configuration.
type ConfigState int

const (
	// ConfigAdminDisabled: Admin API not enabled (stock AIO configuration).
	ConfigAdminDisabled ConfigState = iota
	// ConfigAdminLocal: Admin API enabled and bound to localhost.
	ConfigAdminLocal
	// ConfigAdminOther: Admin API enabled with a non-local binding; not touched.
	ConfigAdminOther
)

// InspectConfig reports whether the Admin API is enabled and how it is bound.
func InspectConfig(text string) ConfigState {
	if !reAdminWSEnable.MatchString(text) {
		return ConfigAdminDisabled
	}
	m := reAdminWSIP.FindStringSubmatch(text)
	if m != nil && (m[1] == "127.0.0.1" || m[1] == "::1") {
		return ConfigAdminLocal
	}
	return ConfigAdminOther
}

// PatchConfig enables the Admin API on 127.0.0.1 with a localhost-only ACL.
// Everything else in the file stays unchanged.
func PatchConfig(text string) (string, error) {
	switch InspectConfig(text) {
	case ConfigAdminLocal:
		return text, nil
	case ConfigAdminOther:
		return "", fmt.Errorf("admin_ws is already enabled without a localhost binding; not changing it")
	}
	loc := reAdminWS.FindStringSubmatchIndex(text)
	if loc == nil {
		return "", fmt.Errorf("no admin_ws setting found; unknown configuration format")
	}
	indent := text[loc[2]:loc[3]]
	if indent == "" {
		indent = "\t"
	}
	text = text[:loc[0]] + indent + "admin_ws = true\t\t\t\t\t# hpb-live: enable the Admin API WebSockets API" + text[loc[1]:]

	ipLine := indent + `admin_ws_ip = "127.0.0.1"` + "\t\t# hpb-live: Admin API only on localhost"
	aclLine := indent + `admin_ws_acl = "127."` + "\t\t\t\t# hpb-live: only accept requests from localhost"

	if m := reAdminWSIP.FindStringIndex(text); m != nil {
		text = text[:m[0]] + ipLine + text[m[1]:]
	} else if m := reAdminWSIPC.FindStringIndex(text); m != nil {
		text = text[:m[0]] + ipLine + text[m[1]:]
	} else {
		text = insertAfterAdminWS(text, ipLine)
	}
	if m := reAdminWSACL.FindStringIndex(text); m != nil {
		text = text[:m[0]] + aclLine + text[m[1]:]
	} else if m := reAdminWSACLC.FindStringIndex(text); m != nil {
		text = text[:m[0]] + aclLine + text[m[1]:]
	} else {
		text = insertAfterAdminWS(text, aclLine)
	}
	if !strings.HasPrefix(text, PatchMarker) {
		text = PatchMarker + "\n" + text
	}
	if InspectConfig(text) != ConfigAdminLocal {
		return "", fmt.Errorf("patch verification failed")
	}
	return text, nil
}

func insertAfterAdminWS(text, line string) string {
	loc := reAdminWS.FindStringIndex(text)
	if loc == nil {
		return text
	}
	return text[:loc[1]] + "\n" + line + text[loc[1]:]
}
