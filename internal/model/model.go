// Package model holds the types and validation rules shared by the store,
// the bait surfaces and the admin API (docs/api.md §2, §3.4).
package model

import (
	"encoding/json"
	"time"
)

// Bait kinds.
const (
	KindSSHPassword = "ssh_password"
	KindAPIKey      = "api_key"
	KindURLToken    = "url_token"
)

// Hit channels.
const (
	ChannelSSH  = "ssh"
	ChannelHTTP = "http"
)

// timeLayout is RFC 3339, UTC, fixed millisecond precision.
const timeLayout = "2006-01-02T15:04:05.000Z"

// FormatTime renders t the way every API timestamp is rendered.
func FormatTime(t time.Time) string { return t.UTC().Format(timeLayout) }

// Time marshals as an RFC 3339 UTC millisecond timestamp.
type Time time.Time

func (t Time) MarshalJSON() ([]byte, error) {
	return json.Marshal(FormatTime(time.Time(t)))
}

// Hit is one recorded bait use.
type Hit struct {
	HitID      int64       `json:"hit_id"`
	BaitID     string      `json:"bait_id"`
	Kind       string      `json:"kind"`
	Channel    string      `json:"channel"`
	ObservedAt Time        `json:"observed_at"`
	SourceIP   string      `json:"source_ip"`
	SourcePort int         `json:"source_port"`
	SSH        *SSHDetail  `json:"ssh,omitempty"`
	HTTP       *HTTPDetail `json:"http,omitempty"`
}

type SSHDetail struct {
	Username      string `json:"username"`
	ClientVersion string `json:"client_version"`
	AttemptInConn int    `json:"attempt_in_conn"`
}

type HTTPDetail struct {
	Host        string            `json:"host"`
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Query       string            `json:"query"`
	MatchedIn   string            `json:"matched_in"`
	UserAgent   string            `json:"user_agent"`
	Headers     map[string]string `json:"headers"`
	BodySize    int64             `json:"body_size"`
	BodySHA256  string            `json:"body_sha256"`
	BodyPreview string            `json:"body_preview"`
}

// ValidKind reports whether kind is one of the known bait kinds.
func ValidKind(kind string) bool {
	switch kind {
	case KindSSHPassword, KindAPIKey, KindURLToken:
		return true
	}
	return false
}

// ValidValue checks value against the §2 format for kind.
func ValidValue(kind, value string) bool {
	switch kind {
	case KindSSHPassword:
		return len(value) >= 8 && len(value) <= 64 && isPrintableNoSpace(value)
	case KindAPIKey:
		return len(value) >= 20 && len(value) <= 200 && isPrintableNoSpace(value)
	case KindURLToken:
		return len(value) >= 16 && len(value) <= 64 && isIDChars(value)
	}
	return false
}

// ValidBaitID checks the bait_id format: 1–64 of [A-Za-z0-9_-].
func ValidBaitID(id string) bool {
	return len(id) >= 1 && len(id) <= 64 && isIDChars(id)
}

func isPrintableNoSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func isIDChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
