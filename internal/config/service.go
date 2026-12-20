package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

type Service struct {
	Enabled         bool     `json:"enabled"`
	Listen          string   `json:"listen"`
	AdvertisedHosts []string `json:"advertised_hosts"`
	RealIPFrom      []string `json:"real_ip_from,omitempty"`
}

func (c *Config) Services() map[string]Service {
	h, s := c.Baits.HTTP, c.Baits.SSH
	return map[string]Service{
		"http": {Enabled: len(h.AdvertisedHosts) > 0, Listen: h.Listen, AdvertisedHosts: h.AdvertisedHosts, RealIPFrom: h.RealIPFrom},
		"ssh":  {Enabled: len(s.AdvertisedHosts) > 0, Listen: s.Listen, AdvertisedHosts: s.AdvertisedHosts},
	}
}

func validateListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if _, err := netip.ParseAddr(host); host != "" && err != nil && !validHost(host) {
		return errors.New("监听地址应为本地 IP 或主机名，可留空")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return errors.New("端口须为 1 到 65535 的整数")
	}
	return nil
}

func (s Service) Validate(name string) error {
	if err := validateListen(s.Listen); err != nil {
		return fmt.Errorf("baits.%s.listen: %w", name, err)
	}
	if s.Enabled && len(s.AdvertisedHosts) == 0 {
		return fmt.Errorf("baits.%s.advertised_hosts: 启动前请填写至少一个公布地址", name)
	}
	for i, h := range s.AdvertisedHosts {
		if ip, err := netip.ParseAddr(h); err == nil && ip.Zone() == "" {
			continue
		}
		if !validHost(h) {
			return fmt.Errorf("baits.%s.advertised_hosts[%d]: 请填写域名或 IP，不含协议、端口和路径", name, i)
		}
	}
	if name != "http" && len(s.RealIPFrom) > 0 {
		return errors.New("real_ip_from 仅用于 HTTP")
	}
	_, err := s.Proxies()
	return err
}

func validHost(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func (s Service) Proxies() ([]netip.Prefix, error) {
	return parsePrefixes("baits.http.real_ip_from", s.RealIPFrom)
}

func Allow(entries []string) ([]netip.Prefix, error) {
	if len(entries) == 0 {
		return nil, errors.New("admin.allow 不能为空")
	}
	return parsePrefixes("admin.allow", entries)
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
