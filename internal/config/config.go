package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

const (
	DefaultDownloadArchiveMaxBytes int64 = 4 * 1024 * 1024 * 1024 // 4 GiB
	DefaultMapLightStyle                 = "https://tiles.openfreemap.org/styles/liberty"
	DefaultMapDarkStyle                  = "https://tiles.openfreemap.org/styles/dark"
	DefaultMapTileURL                    = "https://tile.openstreetmap.org/{z}/{x}/{y}.png"
)

var externalLibraryNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

type MapConfig struct {
	Enabled    bool   `json:"enabled"`
	LightStyle string `json:"light_style"`
	DarkStyle  string `json:"dark_style"`
	TileURL    string `json:"tile_url"`
}

type ReverseGeocodingConfig struct {
	Enabled *bool `json:"enabled"`
}

type PasskeyConfig struct {
	Enabled           bool     `json:"enabled"`
	Domain            string   `json:"domain"`
	AdditionalDomains []string `json:"additional_domains"`
}

func (p PasskeyConfig) AllowedOrigins() []string {
	seen := make(map[string]struct{}, 1+len(p.AdditionalDomains))
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	add(p.Domain)
	for _, d := range p.AdditionalDomains {
		add(d)
	}
	return out
}

type ExternalLibrary struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type Config struct {
	Listen                  string            `json:"listen"`
	DataDir                 string            `json:"data_dir"`
	StorageDir              string            `json:"storage_dir"`
	ExternalLibraries       []ExternalLibrary `json:"external_libraries"`
	ExternalDomain          string            `json:"external_domain"`
	FFmpegPath              string            `json:"ffmpeg_path"`
	ServerVersion           string            `json:"server_version"`
	ServerPrerelease        *int              `json:"server_prerelease"`
	ServerFeatureLevel      int               `json:"server_feature_level"`
	CaptureUnknownAPI       bool              `json:"capture_unknown_api"`
	TrashDays               int               `json:"trash_days"`
	DownloadArchiveMaxBytes int64             `json:"download_archive_max_bytes"`
	TrustedProxies          []string               `json:"trusted_proxies"`
	Map                     MapConfig              `json:"map"`
	ReverseGeocoding        ReverseGeocodingConfig `json:"reverse_geocoding"`
	Passkey                 PasskeyConfig          `json:"passkey"`
}

func boolPtr(v bool) *bool { return &v }

func (c Config) ReverseGeocodingEnabled() bool {
	return c.ReverseGeocoding.Enabled == nil || *c.ReverseGeocoding.Enabled
}

func Default() Config {
	return Config{
		Listen:                  ":2283",
		DataDir:                 "data",
		StorageDir:              "library",
		ServerVersion:           "4.0.1",
		ServerPrerelease:        nil,
		ServerFeatureLevel:      1,
		CaptureUnknownAPI:       true,
		TrashDays:               30,
		DownloadArchiveMaxBytes: DefaultDownloadArchiveMaxBytes,
		TrustedProxies:          []string{"127.0.0.1", "::1"},
		ReverseGeocoding:        ReverseGeocodingConfig{Enabled: boolPtr(true)},
	}
}

// Load reads JSON config from path and fills empty fields with defaults.
// When optional is true and the file does not exist, Default() is returned.
func Load(path string, optional bool) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	if strings.TrimSpace(cfg.Listen) == "" {
		cfg.Listen = ":2283"
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		cfg.DataDir = "data"
	}
	if strings.TrimSpace(cfg.StorageDir) == "" {
		cfg.StorageDir = "library"
	}
	if strings.TrimSpace(cfg.ServerVersion) == "" {
		cfg.ServerVersion = "4.0.1"
	}
	if cfg.ServerFeatureLevel <= 0 {
		cfg.ServerFeatureLevel = 1
	}
	if cfg.TrashDays < 0 {
		return Config{}, fmt.Errorf("invalid trash_days %d: must be >= 0", cfg.TrashDays)
	}
	if cfg.DownloadArchiveMaxBytes < 0 {
		return Config{}, fmt.Errorf("invalid download_archive_max_bytes %d: must be >= 0", cfg.DownloadArchiveMaxBytes)
	}
	if cfg.DownloadArchiveMaxBytes == 0 {
		cfg.DownloadArchiveMaxBytes = DefaultDownloadArchiveMaxBytes
	}
	if _, _, _, err := cfg.ParseVersion(); err != nil {
		return Config{}, err
	}
	if _, err := cfg.ParseTrustedProxies(); err != nil {
		return Config{}, err
	}
	normalizedLibs, err := cfg.ValidateExternalLibraries()
	if err != nil {
		return Config{}, err
	}
	cfg.ExternalLibraries = normalizedLibs
	extDomain, err := cfg.ValidateExternalDomain()
	if err != nil {
		return Config{}, err
	}
	cfg.ExternalDomain = extDomain
	mapCfg, err := cfg.ValidateMap()
	if err != nil {
		return Config{}, err
	}
	cfg.Map = mapCfg
	passkeyCfg, err := cfg.ValidatePasskey()
	if err != nil {
		return Config{}, err
	}
	cfg.Passkey = passkeyCfg
	return cfg, nil
}

func validateHTTPURL(field, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid %s %q: %w", field, s, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("invalid %s %q: scheme must be http or https", field, s)
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("invalid %s %q: host is required", field, s)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid %s %q: userinfo is not allowed", field, s)
	}
	u.Scheme = scheme
	return s, nil
}

// ValidateMap checks any non-empty map URLs are valid http(s) URLs and fills open-source
// keyless defaults when map.enabled is true.
func (c Config) ValidateMap() (MapConfig, error) {
	m := c.Map
	var err error
	if m.LightStyle, err = validateHTTPURL("map.light_style", m.LightStyle); err != nil {
		return MapConfig{}, err
	}
	if m.DarkStyle, err = validateHTTPURL("map.dark_style", m.DarkStyle); err != nil {
		return MapConfig{}, err
	}
	if m.TileURL, err = validateHTTPURL("map.tile_url", m.TileURL); err != nil {
		return MapConfig{}, err
	}
	if m.Enabled {
		if m.LightStyle == "" {
			m.LightStyle = DefaultMapLightStyle
		}
		if m.DarkStyle == "" {
			m.DarkStyle = DefaultMapDarkStyle
		}
		if m.TileURL == "" {
			m.TileURL = DefaultMapTileURL
		}
	}
	return m, nil
}

// EffectiveMapConfig returns empty style/tile URLs when disabled and fills defaults when enabled.
func (c Config) EffectiveMapConfig() MapConfig {
	if !c.Map.Enabled {
		return MapConfig{Enabled: false}
	}
	m := c.Map
	if strings.TrimSpace(m.LightStyle) == "" {
		m.LightStyle = DefaultMapLightStyle
	}
	if strings.TrimSpace(m.DarkStyle) == "" {
		m.DarkStyle = DefaultMapDarkStyle
	}
	if strings.TrimSpace(m.TileURL) == "" {
		m.TileURL = DefaultMapTileURL
	}
	return m
}

// ValidatePasskey ensures enabled passkey config specifies a primary origin and any additional
// origins as strict https:// origins (or http://localhost[:port] for automated testing).
func (c Config) ValidatePasskey() (PasskeyConfig, error) {
	p := c.Passkey
	if !p.Enabled {
		return p, nil
	}
	domain, err := validatePasskeyOrigin("passkey.domain", p.Domain)
	if err != nil {
		return PasskeyConfig{}, err
	}
	p.Domain = domain
	if len(p.AdditionalDomains) > 0 {
		seen := map[string]struct{}{domain: {}}
		normalized := make([]string, 0, len(p.AdditionalDomains))
		for i, raw := range p.AdditionalDomains {
			orig, err := validatePasskeyOrigin(fmt.Sprintf("passkey.additional_domains[%d]", i), raw)
			if err != nil {
				return PasskeyConfig{}, err
			}
			if _, dup := seen[orig]; dup {
				continue
			}
			seen[orig] = struct{}{}
			normalized = append(normalized, orig)
		}
		p.AdditionalDomains = normalized
	}
	return p, nil
}

func validatePasskeyOrigin(field, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("invalid %s: origin is required", field)
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid %s %q: %w", field, s, err)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid %s %q: userinfo is not allowed", field, s)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("invalid %s %q: query string is not allowed", field, s)
	}
	if u.Fragment != "" {
		return "", fmt.Errorf("invalid %s %q: fragment is not allowed", field, s)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("invalid %s %q: path is not allowed", field, s)
	}
	scheme := strings.ToLower(u.Scheme)
	hostname := strings.ToLower(u.Hostname())
	if u.Host == "" || hostname == "" {
		return "", fmt.Errorf("invalid %s %q: host is required", field, s)
	}
	switch scheme {
	case "https":
	case "http":
		if hostname != "localhost" {
			return "", fmt.Errorf("invalid %s %q: http is only allowed for localhost", field, s)
		}
	default:
		return "", fmt.Errorf("invalid %s %q: scheme must be https (or http for localhost)", field, s)
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return fmt.Sprintf("%s://%s:%s", scheme, hostname, port), nil
	}
	return fmt.Sprintf("%s://%s", scheme, hostname), nil
}

// ValidateExternalDomain checks that external_domain, when provided, is a valid http:// or https://
// origin/base URL without query, fragment, or userinfo, and strips trailing slashes.
func (c Config) ValidateExternalDomain() (string, error) {
	raw := strings.TrimSpace(c.ExternalDomain)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid external_domain %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("invalid external_domain %q: scheme must be http or https", raw)
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("invalid external_domain %q: host is required", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid external_domain %q: userinfo is not allowed", raw)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("invalid external_domain %q: query string is not allowed", raw)
	}
	if u.Fragment != "" {
		return "", fmt.Errorf("invalid external_domain %q: fragment is not allowed", raw)
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// ValidateExternalLibraries checks external library names and ensures paths are distinct and do not
// overlap or nest with storage_dir, data_dir, or each other.
func (c Config) ValidateExternalLibraries() ([]ExternalLibrary, error) {
	if len(c.ExternalLibraries) == 0 {
		return nil, nil
	}

	type namedPath struct {
		label string
		abs   string
	}
	storageAbs, err := normalizeAbsPath(c.StorageDir)
	if err != nil {
		return nil, fmt.Errorf("resolve storage_dir %q: %w", c.StorageDir, err)
	}
	dataAbs, err := normalizeAbsPath(c.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data_dir %q: %w", c.DataDir, err)
	}
	claimed := []namedPath{
		{label: "storage_dir", abs: storageAbs},
		{label: "data_dir", abs: dataAbs},
	}

	seenNames := make(map[string]struct{}, len(c.ExternalLibraries))
	out := make([]ExternalLibrary, 0, len(c.ExternalLibraries))

	for i, raw := range c.ExternalLibraries {
		name := strings.TrimSpace(raw.Name)
		if name == "" {
			return nil, fmt.Errorf("external_libraries[%d]: name is required", i)
		}
		if !externalLibraryNameRe.MatchString(name) {
			return nil, fmt.Errorf("external_libraries[%d]: invalid name %q (allowed: a-z, A-Z, 0-9, _, -)", i, name)
		}
		lowerName := strings.ToLower(name)
		if lowerName == "library" {
			return nil, fmt.Errorf("external_libraries[%d]: name %q is reserved", i, name)
		}
		if _, dup := seenNames[lowerName]; dup {
			return nil, fmt.Errorf("external_libraries[%d]: duplicate name %q", i, name)
		}
		seenNames[lowerName] = struct{}{}

		rawPath := strings.TrimSpace(raw.Path)
		if rawPath == "" {
			return nil, fmt.Errorf("external_libraries[%d] (%s): path is required", i, name)
		}
		extAbs, err := normalizeAbsPath(rawPath)
		if err != nil {
			return nil, fmt.Errorf("external_libraries[%d] (%s): invalid path %q: %w", i, name, rawPath, err)
		}
		label := fmt.Sprintf("external_libraries[%s]", name)
		for _, prev := range claimed {
			if pathsOverlap(extAbs, prev.abs) {
				return nil, fmt.Errorf("%s (%q) overlaps with %s (%q)", label, extAbs, prev.label, prev.abs)
			}
		}
		claimed = append(claimed, namedPath{label: label, abs: extAbs})
		out = append(out, ExternalLibrary{Name: name, Path: extAbs})
	}
	return out, nil
}

func normalizeAbsPath(p string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(p))
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func pathsOverlap(a, b string) bool {
	ca, cb := a, b
	if runtime.GOOS == "windows" {
		ca = strings.ToLower(ca)
		cb = strings.ToLower(cb)
	}
	return isSameOrSubdir(ca, cb) || isSameOrSubdir(cb, ca)
}

func isSameOrSubdir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (c Config) DBPath() string {
	return filepath.Join(c.DataDir, "lumajar.db")
}

func (c Config) ThumbsDir() string {
	return filepath.Join(c.DataDir, "thumbs")
}

func (c Config) ProfilesDir() string {
	return filepath.Join(c.DataDir, "profiles")
}

func (c Config) LogsDir() string {
	return filepath.Join(filepath.Dir(filepath.Clean(c.DataDir)), "logs")
}

func (c Config) ParseVersion() (major, minor, patch int, err error) {
	v := strings.TrimPrefix(strings.TrimSpace(c.ServerVersion), "v")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("invalid server_version %q: expected major.minor.patch", c.ServerVersion)
	}
	major, err = strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return 0, 0, 0, fmt.Errorf("invalid major version in %q", c.ServerVersion)
	}
	minor, err = strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return 0, 0, 0, fmt.Errorf("invalid minor version in %q", c.ServerVersion)
	}
	patch, err = strconv.Atoi(parts[2])
	if err != nil || patch < 0 {
		return 0, 0, 0, fmt.Errorf("invalid patch version in %q", c.ServerVersion)
	}
	return major, minor, patch, nil
}

func (c Config) ParseTrustedProxies() ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(c.TrustedProxies))
	for _, raw := range c.TrustedProxies {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			p, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted_proxies CIDR %q: %w", entry, err)
			}
			prefixes = append(prefixes, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted_proxies IP %q: %w", entry, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}
