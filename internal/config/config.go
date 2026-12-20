// Package config loads HoneyHit settings from config.yml.
package config

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	DBPath          string   `yaml:"db_path"`
	PublicHosts     []string `yaml:"public_hosts"`
	PublicSSHHost   string   `yaml:"public_ssh_host"`
	SSHListen       string   `yaml:"ssh_listen"`
	HTTPListen      string   `yaml:"http_listen"`
	AdminListen     string   `yaml:"admin_listen"`
	AdminToken      string   `yaml:"admin_token"`
	AdminAllowCIDRs []string `yaml:"admin_allow_cidrs"`
	TrustedProxies  []string `yaml:"trusted_proxies"`

	// Parsed forms of AdminAllowCIDRs and TrustedProxies; plain addresses
	// become /32 or /128.
	AdminAllow []netip.Prefix `yaml:"-"`
	Trusted    []netip.Prefix `yaml:"-"`
}

// Load reads the required config.yml in the working directory.
func Load() (*Config, error) {
	const path = "config.yml"
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	c.DBPath = cmp.Or(c.DBPath, "/data/honeyhit.db")
	c.SSHListen = cmp.Or(c.SSHListen, ":22")
	c.HTTPListen = cmp.Or(c.HTTPListen, "127.0.0.1:8080")
	c.AdminListen = cmp.Or(c.AdminListen, ":8443")
	if len(c.TrustedProxies) == 0 {
		c.TrustedProxies = []string{"127.0.0.1/32", "::1/128"}
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.AdminToken == "" {
		c.AdminToken, err = loadOrCreateAdminToken()
		if err != nil {
			return nil, err
		}
	}
	return &c, nil
}

func loadOrCreateAdminToken() (string, error) {
	const path = "admin.token"
	const size = 32
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return "", errors.New("admin.token must be a regular file accessible only to its owner (chmod 600 admin.token)")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		token := strings.TrimSuffix(string(data), "\n")
		if decoded, err := hex.DecodeString(token); err != nil || len(decoded) != size {
			return "", errors.New("invalid admin.token: expected 64 hexadecimal characters")
		}
		return token, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	var key [size]byte
	rand.Read(key[:])
	token := hex.EncodeToString(key[:])
	// Never overwrite a token created by another process during startup.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := f.WriteString(token + "\n")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return "", err
	}
	return token, nil
}

func (c *Config) validate() error {
	var errs []error
	if c.AdminToken != "" && len(c.AdminToken) < 32 {
		errs = append(errs, errors.New("admin_token must be at least 32 bytes"))
	}
	if len(c.AdminAllowCIDRs) == 0 {
		errs = append(errs, errors.New("admin_allow_cidrs is required"))
	}
	var err error
	if c.AdminAllow, err = parsePrefixes("admin_allow_cidrs", c.AdminAllowCIDRs); err != nil {
		errs = append(errs, err)
	}
	if c.Trusted, err = parsePrefixes("trusted_proxies", c.TrustedProxies); err != nil {
		errs = append(errs, err)
	}
	for _, h := range c.PublicHosts {
		if h == "" || strings.ContainsAny(h, "/: ") {
			errs = append(errs, fmt.Errorf("public_hosts: %q must be a bare host name", h))
		}
	}
	for key, addr := range map[string]string{
		"ssh_listen": c.SSHListen, "http_listen": c.HTTPListen, "admin_listen": c.AdminListen,
	} {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
	}
	return errors.Join(errs...)
}

func parsePrefixes(key string, entries []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	var errs []error
	for _, s := range entries {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				errs = append(errs, fmt.Errorf("%s: invalid entry %q", key, s))
				continue
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		out = append(out, p.Masked())
	}
	return out, errors.Join(errs...)
}
