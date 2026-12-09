// Package config reads the runtime configuration from environment variables.
package config

import (
	"fmt"
	"github.com/commifreak/hpb-live/internal/turntest"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings of hpb-live.
type Config struct {
	Listen string

	AuthDisabled bool
	AuthUsername string
	AuthPassword string

	SignalingURL string

	JanusEnabled     bool
	JanusAdminURL    string
	JanusAdminSecret string
	JanusConcurrency int
	JanusPatchConfig bool
	JanusAutoRestart bool

	// TURN for Janus' own relay candidates (written to janus.jcfg)
	JanusTURN       bool
	JanusTURNServer string
	JanusTURNPort   int
	JanusTURNType   string
	JanusTURNSecret string
	JanusTURNTTL    time.Duration

	// STUN/TURN server test
	TURNTestInterval time.Duration
	TURNTestTargets  []turntest.Target

	PollInterval      time.Duration
	JanusPollInterval time.Duration
	HTTPTimeout       time.Duration

	DataDir         string
	RetentionRaw    time.Duration
	RetentionMinute time.Duration
	RetentionHour   time.Duration

	MetricsEnabled bool
	MetricsToken   string

	Debug bool

	ProcRoot      string
	NetInterfaces []string

	// Alert thresholds (UI highlighting only).
	FDWarnPercent   float64
	LossWarnPercent float64
}

// Load reads the configuration from the environment and validates it.
func Load() (*Config, error) {
	c := &Config{
		Listen:           env("LISTEN", ":8090"),
		AuthDisabled:     envBool("AUTH_DISABLED", false),
		AuthUsername:     env("AUTH_USERNAME", "admin"),
		AuthPassword:     os.Getenv("AUTH_PASSWORD"),
		SignalingURL:     strings.TrimRight(env("SIGNALING_URL", "http://127.0.0.1:8081"), "/"),
		JanusEnabled:     envBool("JANUS_ENABLED", true),
		JanusAdminURL:    env("JANUS_ADMIN_URL", "ws://127.0.0.1:7188"),
		JanusAdminSecret: env("JANUS_ADMIN_SECRET", "janusoverlord"),
		JanusConcurrency: envInt("JANUS_CONCURRENCY", 16),
		JanusPatchConfig: envBool("JANUS_PATCH_CONFIG", false),
		JanusAutoRestart: envBool("JANUS_AUTO_RESTART", false),
		JanusTURN:        envBool("JANUS_TURN", false),
		JanusTURNServer:  os.Getenv("JANUS_TURN_SERVER"),
		JanusTURNPort:    envInt("JANUS_TURN_PORT", 0),
		JanusTURNType:    strings.ToLower(env("JANUS_TURN_TYPE", "udp")),
		JanusTURNSecret:  os.Getenv("JANUS_TURN_SECRET"),
		JanusTURNTTL:     envDuration("JANUS_TURN_TTL", 90*24*time.Hour),
		TURNTestInterval: envDuration("TURN_TEST_INTERVAL", 15*time.Minute),
		PollInterval:     envDuration("POLL_INTERVAL", 5*time.Second),
		HTTPTimeout:      envDuration("HTTP_TIMEOUT", 4*time.Second),
		DataDir:          env("DATA_DIR", "/data"),
		RetentionRaw:     envDuration("RETENTION_RAW", 48*time.Hour),
		RetentionMinute:  envDuration("RETENTION_MINUTE", 30*24*time.Hour),
		RetentionHour:    envDuration("RETENTION_HOUR", 365*24*time.Hour),
		MetricsEnabled:   envBool("METRICS_ENABLED", false),
		MetricsToken:     os.Getenv("METRICS_TOKEN"),
		Debug:            envBool("DEBUG", false),
		ProcRoot:         strings.TrimRight(env("PROC_ROOT", "/proc"), "/"),
		NetInterfaces:    envList("NET_INTERFACES"),
		FDWarnPercent:    envFloat("FD_WARN_PERCENT", 80),
		LossWarnPercent:  envFloat("LOSS_WARN_PERCENT", 5),
	}
	c.JanusPollInterval = envDuration("JANUS_POLL_INTERVAL", c.PollInterval)

	switch c.JanusTURNType {
	case "udp", "tcp", "tls":
	default:
		return nil, fmt.Errorf("JANUS_TURN_TYPE must be udp, tcp or tls")
	}
	if t, err := turntest.ParseTargets(os.Getenv("TURN_TEST_TARGETS")); err != nil {
		return nil, err
	} else {
		c.TURNTestTargets = t
	}
	if c.TURNTestInterval > 0 && c.TURNTestInterval < time.Minute {
		c.TURNTestInterval = time.Minute
	}
	if c.JanusTURNTTL < 24*time.Hour {
		return nil, fmt.Errorf("JANUS_TURN_TTL must be at least 24h")
	}
	if !c.AuthDisabled && c.AuthPassword == "" {
		return nil, fmt.Errorf("AUTH_PASSWORD must be set (or set AUTH_DISABLED=true to run without login)")
	}
	if c.PollInterval < time.Second {
		return nil, fmt.Errorf("POLL_INTERVAL must be at least 1s")
	}
	if c.JanusPollInterval < time.Second {
		return nil, fmt.Errorf("JANUS_POLL_INTERVAL must be at least 1s")
	}
	if c.JanusConcurrency < 1 {
		c.JanusConcurrency = 1
	}
	return c, nil
}

// Summary returns the configuration with secrets masked, for logs and debug bundles.
func (c *Config) Summary() map[string]any {
	mask := func(s string) string {
		if s == "" {
			return "(unset)"
		}
		return "(set)"
	}
	return map[string]any{
		"listen":              c.Listen,
		"auth_disabled":       c.AuthDisabled,
		"auth_username":       mask(c.AuthUsername),
		"auth_password":       mask(c.AuthPassword),
		"signaling_url":       c.SignalingURL,
		"janus_enabled":       c.JanusEnabled,
		"janus_admin_url":     c.JanusAdminURL,
		"janus_admin_secret":  mask(c.JanusAdminSecret),
		"janus_concurrency":   c.JanusConcurrency,
		"janus_patch_config":  c.JanusPatchConfig,
		"janus_auto_restart":  c.JanusAutoRestart,
		"janus_turn":          c.JanusTURN,
		"janus_turn_server":   mask(c.JanusTURNServer),
		"janus_turn_port":     c.JanusTURNPort,
		"janus_turn_type":     c.JanusTURNType,
		"janus_turn_secret":   mask(c.JanusTURNSecret),
		"janus_turn_ttl":      c.JanusTURNTTL.String(),
		"turn_test_interval":  c.TURNTestInterval.String(),
		"turn_test_targets":   c.TURNTestTargets,
		"poll_interval":       c.PollInterval.String(),
		"janus_poll_interval": c.JanusPollInterval.String(),
		"http_timeout":        c.HTTPTimeout.String(),
		"data_dir":            c.DataDir,
		"retention_raw":       c.RetentionRaw.String(),
		"retention_minute":    c.RetentionMinute.String(),
		"retention_hour":      c.RetentionHour.String(),
		"metrics_enabled":     c.MetricsEnabled,
		"metrics_token":       mask(c.MetricsToken),
		"debug":               c.Debug,
		"proc_root":           c.ProcRoot,
		"net_interfaces":      c.NetInterfaces,
		"fd_warn_percent":     c.FDWarnPercent,
		"loss_warn_percent":   c.LossWarnPercent,
	}
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.ToLower(env(key, ""))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(env(key, "")); err == nil {
		return n
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if f, err := strconv.ParseFloat(env(key, ""), 64); err == nil {
		return f
	}
	return def
}

// envDuration accepts Go durations ("5s", "48h") and plain day values ("30d").
func envDuration(key string, def time.Duration) time.Duration {
	v := env(key, "")
	if v == "" {
		return def
	}
	if strings.HasSuffix(v, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(v, "d")); err == nil {
			return time.Duration(n) * 24 * time.Hour
		}
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	return def
}

func envList(key string) []string {
	v := env(key, "")
	if v == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
