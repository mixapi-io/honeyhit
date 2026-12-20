// Package config loads HoneyHit settings from config.yml.
package config

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Database struct {
		Path string `yaml:"path"`
	} `yaml:"database"`
	Admin struct {
		Listen string   `yaml:"listen"`
		Token  string   `yaml:"token"`
		Allow  []string `yaml:"allow"`
	} `yaml:"admin"`
	Baits struct {
		HTTP struct {
			Listen          string   `yaml:"listen"`
			AdvertisedHosts []string `yaml:"advertised_hosts"`
			RealIPFrom      []string `yaml:"real_ip_from"`
		} `yaml:"http"`
		SSH struct {
			Listen          string   `yaml:"listen"`
			AdvertisedHosts []string `yaml:"advertised_hosts"`
		} `yaml:"ssh"`
	} `yaml:"baits"`

	AdminAllow []netip.Prefix `yaml:"-"`
	RealIPFrom []netip.Prefix `yaml:"-"`
}

type legacyConfig struct {
	DBPath          string   `yaml:"db_path"`
	PublicHosts     []string `yaml:"public_hosts"`
	PublicSSHHost   string   `yaml:"public_ssh_host"`
	SSHListen       string   `yaml:"ssh_listen"`
	HTTPListen      string   `yaml:"http_listen"`
	AdminListen     string   `yaml:"admin_listen"`
	AdminToken      string   `yaml:"admin_token"`
	AdminAllowCIDRs []string `yaml:"admin_allow_cidrs"`
	TrustedProxies  []string `yaml:"trusted_proxies"`
}

// Preserve the old defaults, especially the location of the existing database.
func (old *legacyConfig) convert() (*Config, error) {
	if len(old.AdminAllowCIDRs) == 0 {
		return nil, errors.New("admin_allow_cidrs is required")
	}
	if old.AdminToken != "" && len(old.AdminToken) < 32 {
		return nil, errors.New("admin_token must be at least 32 bytes")
	}
	c := new(Config)
	c.Database.Path = cmp.Or(old.DBPath, "/data/honeyhit.db")
	c.Admin.Listen = cmp.Or(old.AdminListen, ":8443")
	c.Admin.Token = old.AdminToken
	c.Admin.Allow = old.AdminAllowCIDRs
	c.Baits.HTTP.Listen = old.HTTPListen
	c.Baits.HTTP.AdvertisedHosts = old.PublicHosts
	c.Baits.HTTP.RealIPFrom = old.TrustedProxies
	c.Baits.SSH.Listen = old.SSHListen
	if old.PublicSSHHost != "" {
		c.Baits.SSH.AdvertisedHosts = []string{old.PublicSSHHost}
	}
	return c, nil
}

func decode(data []byte) (*Config, error) {
	// The decoder allocates each inline pointer only if its keys are present.
	var file struct {
		Current *Config       `yaml:",inline"`
		Legacy  *legacyConfig `yaml:",inline"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected a single YAML document")
	}
	if file.Legacy != nil {
		if file.Current != nil {
			return nil, errors.New("cannot mix legacy and nested configuration fields")
		}
		return file.Legacy.convert()
	}
	if file.Current == nil {
		return nil, errors.New("expected database, admin or baits configuration")
	}
	return file.Current, nil
}

// Load reads the required config.yml in the working directory.
func Load() (*Config, error) {
	const path = "config.yml"
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := decode(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	c.Database.Path = cmp.Or(c.Database.Path, "./honeyhit.db")
	c.Admin.Listen = cmp.Or(c.Admin.Listen, "127.0.0.1:8443")
	if c.Admin.Allow == nil {
		c.Admin.Allow = []string{"127.0.0.1"}
	}
	c.Baits.SSH.Listen = cmp.Or(c.Baits.SSH.Listen, ":22")
	c.Baits.HTTP.Listen = cmp.Or(c.Baits.HTTP.Listen, "127.0.0.1:8080")
	if len(c.Baits.HTTP.RealIPFrom) == 0 {
		c.Baits.HTTP.RealIPFrom = []string{"127.0.0.1/32", "::1/128"}
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.Admin.Token == "" {
		c.Admin.Token, err = loadOrCreateAdminToken()
		if err != nil {
			return nil, err
		}
	}
	return c, nil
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
	if c.Admin.Token != "" && len(c.Admin.Token) < 32 {
		errs = append(errs, errors.New("admin.token must be at least 32 bytes"))
	}
	if len(c.Admin.Allow) == 0 {
		errs = append(errs, errors.New("admin.allow must not be empty"))
	}
	var err error
	if c.AdminAllow, err = parsePrefixes("admin.allow", c.Admin.Allow); err != nil {
		errs = append(errs, err)
	}
	if c.RealIPFrom, err = parsePrefixes("baits.http.real_ip_from", c.Baits.HTTP.RealIPFrom); err != nil {
		errs = append(errs, err)
	}
	for key, hosts := range map[string][]string{
		"baits.http.advertised_hosts": c.Baits.HTTP.AdvertisedHosts,
		"baits.ssh.advertised_hosts":  c.Baits.SSH.AdvertisedHosts,
	} {
		for i, h := range hosts {
			if ip, err := netip.ParseAddr(h); err == nil && ip.Zone() == "" {
				continue
			}
			if h == "" || strings.ContainsAny(h, `/:?#@[]%\`) || strings.IndexFunc(h, unicode.IsSpace) >= 0 {
				errs = append(errs, fmt.Errorf("%s[%d]: %q must be a bare host name or IP", key, i, h))
			}
		}
	}
	for key, addr := range map[string]string{
		"baits.ssh.listen": c.Baits.SSH.Listen, "baits.http.listen": c.Baits.HTTP.Listen, "admin.listen": c.Admin.Listen,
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
