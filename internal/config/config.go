// Package config loads HoneyHit settings from app.yaml and imports older config.yml files.
package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/crypto/bcrypt"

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

	WebUsername     string         `yaml:"-"`
	WebPasswordHash []byte         `yaml:"-"`
	AdminAllow      []netip.Prefix `yaml:"-"`
	RealIPFrom      []netip.Prefix `yaml:"-"`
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

func decodeYAML(data []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return errors.New("expected a single YAML document")
	}
	return nil
}

func decode(data []byte) (*Config, error) {
	// The decoder allocates each inline pointer only if its keys are present.
	var file struct {
		Current *Config       `yaml:",inline"`
		Legacy  *legacyConfig `yaml:",inline"`
	}
	if err := decodeYAML(data, &file); err != nil {
		return nil, err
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

// An optional admin.allow seeds the allowlist on first initialization.
// Subsequent changes are managed through the web console.
func decodeApp(data []byte) (*Config, error) {
	var app struct {
		Admin struct {
			Listen   string   `yaml:"listen"`
			Username string   `yaml:"username"`
			Password string   `yaml:"password"`
			Allow    []string `yaml:"allow"`
		} `yaml:"admin"`
		Database struct {
			Path string `yaml:"path"`
		} `yaml:"database"`
	}
	if err := decodeYAML(data, &app); err != nil {
		return nil, err
	}
	c := new(Config)
	c.WebUsername = strings.TrimSpace(app.Admin.Username)
	// A missing password disables web login without affecting API clients.
	if password := app.Admin.Password; password != "" {
		if c.WebUsername == "" {
			return nil, errors.New("admin.username is required for web login")
		}
		if strings.TrimSpace(password) == "" || len(password) > 72 {
			return nil, errors.New("admin.password must be nonblank and at most 72 bytes")
		}
		digest, err := bcrypt.GenerateFromPassword([]byte(password), 12)
		if err != nil {
			return nil, err
		}
		c.WebPasswordHash = digest
	}
	c.Admin.Listen = app.Admin.Listen
	c.Admin.Allow = app.Admin.Allow
	c.Database.Path = app.Database.Path
	return c, nil
}

func Load() (*Config, error) {
	path := "app.yaml"
	data, err := os.ReadFile(path)
	parse := decodeApp
	if errors.Is(err, os.ErrNotExist) {
		legacy, legacyErr := os.ReadFile("config.yml")
		if errors.Is(legacyErr, os.ErrNotExist) {
			return nil, err
		}
		path, data, err, parse = "config.yml", legacy, legacyErr, decode
	}
	if err != nil {
		return nil, err
	}
	c, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	c.Database.Path = cmp.Or(c.Database.Path, "./honeyhit.db")
	c.Admin.Listen = cmp.Or(c.Admin.Listen, "127.0.0.1:8443")
	if c.Admin.Allow == nil {
		c.Admin.Allow = []string{"0.0.0.0/0", "::/0"}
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
		c.Admin.Token, err = AdminToken("")
		if err != nil {
			return nil, err
		}
	}
	return c, nil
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
	for name, service := range c.Services() {
		if err := service.Validate(name); err != nil {
			errs = append(errs, err)
		}
	}
	if err := validateListen(c.Admin.Listen); err != nil {
		errs = append(errs, fmt.Errorf("admin.listen: %w", err))
	}
	return errors.Join(errs...)
}
