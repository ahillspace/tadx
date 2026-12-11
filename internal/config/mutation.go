package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// SiteMutation records consent for one server and exact site content URL.
type SiteMutation struct {
	ServerURL      string `yaml:"server_url" json:"server_url"`
	SiteContentURL string `yaml:"site_content_url" json:"site_content_url"`
	Enabled        bool   `yaml:"enabled" json:"enabled"`
}

// CanonicalMutationServer normalizes equivalent Tableau server spellings.
func CanonicalMutationServer(server string) (string, error) {
	if err := validateServerURL(server); err != nil {
		return "", err
	}
	u, err := url.Parse(server)
	if err != nil {
		return "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("server hostname must not be empty")
	}
	if port := u.Port(); port != "" && port != "443" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u.Host = host
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u.String(), nil
}

func validateSiteMutations(settings []SiteMutation) error {
	_, err := IndexSiteMutations(settings)
	return err
}

// MutationIndex holds one snapshot of validated site consent.
type MutationIndex struct {
	sites map[[2]string]mutationEntry
}

type mutationEntry struct {
	position int
	enabled  bool
}

// IndexSiteMutations validates all settings before exposing any consent.
func IndexSiteMutations(settings []SiteMutation) (MutationIndex, error) {
	index := make(map[[2]string]mutationEntry, len(settings))
	for i, setting := range settings {
		server, err := CanonicalMutationServer(setting.ServerURL)
		if err != nil {
			return MutationIndex{}, fmt.Errorf("site mutation server: %w", err)
		}
		key := [2]string{server, setting.SiteContentURL}
		if _, exists := index[key]; exists {
			return MutationIndex{}, fmt.Errorf("duplicate site mutation setting for server %q and site %q", server, setting.SiteContentURL)
		}
		index[key] = mutationEntry{position: i, enabled: setting.Enabled}
	}
	return MutationIndex{sites: index}, nil
}

// Lookup returns the canonical server and the exact site's saved consent, if any.
func (index MutationIndex) Lookup(environment Environment) (string, *bool, error) {
	server, err := CanonicalMutationServer(environment.URL)
	if err != nil {
		return "", nil, err
	}
	if entry, ok := index.sites[[2]string{server, environment.SiteContentURL}]; ok {
		return server, &entry.enabled, nil
	}
	return server, nil, nil
}

// SetMutationSetting returns the canonical consent record assigned to the resolved site.
func (c *Config) SetMutationSetting(environment Environment, enabled bool) (SiteMutation, error) {
	server, err := CanonicalMutationServer(environment.URL)
	if err != nil {
		return SiteMutation{}, err
	}
	index, err := IndexSiteMutations(c.SiteMutations)
	if err != nil {
		return SiteMutation{}, err
	}
	record := SiteMutation{ServerURL: server, SiteContentURL: environment.SiteContentURL, Enabled: enabled}
	if entry, ok := index.sites[[2]string{server, environment.SiteContentURL}]; ok {
		c.SiteMutations[entry.position] = record
	} else {
		c.SiteMutations = append(c.SiteMutations, record)
	}
	return record, nil
}
