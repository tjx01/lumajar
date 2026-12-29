package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadExternalLibrariesValidation(t *testing.T) {
	tmp := t.TempDir()
	storage := filepath.Join(tmp, "library")
	data := filepath.Join(tmp, "data")
	extA := filepath.Join(tmp, "old-photos")
	extB := filepath.Join(tmp, "archive")

	writeCfg := func(name, content string) string {
		t.Helper()
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	baseFields := `"storage_dir":"` + filepath.ToSlash(storage) + `","data_dir":"` + filepath.ToSlash(data) + `"`

	// Valid multiple external libraries (even when directories do not exist yet / drive offline).
	okPath := writeCfg("ok.json", `{`+baseFields+`,"external_libraries":[{"name":"old-photos","path":"`+filepath.ToSlash(extA)+`"},{"name":"Archive_2","path":"`+filepath.ToSlash(extB)+`"}]}`)
	cfg, err := Load(okPath, false)
	if err != nil {
		t.Fatalf("expected valid external_libraries, got error: %v", err)
	}
	if len(cfg.ExternalLibraries) != 2 || cfg.ExternalLibraries[0].Name != "old-photos" {
		t.Fatalf("unexpected external_libraries: %+v", cfg.ExternalLibraries)
	}

	cases := []struct {
		name    string
		libs    string
		wantSub string
	}{
		{"empty name", `[{"name":" ","path":"` + filepath.ToSlash(extA) + `"}]`, "name is required"},
		{"invalid chars", `[{"name":"old/photos","path":"` + filepath.ToSlash(extA) + `"}]`, "invalid name"},
		{"reserved library", `[{"name":"Library","path":"` + filepath.ToSlash(extA) + `"}]`, "reserved"},
		{"duplicate name ci", `[{"name":"Photos","path":"` + filepath.ToSlash(extA) + `"},{"name":"photos","path":"` + filepath.ToSlash(extB) + `"}]`, "duplicate name"},
		{"empty path", `[{"name":"ext","path":""}]`, "path is required"},
		{"overlap storage same", `[{"name":"ext","path":"` + filepath.ToSlash(storage) + `"}]`, "overlaps with storage_dir"},
		{"overlap storage child", `[{"name":"ext","path":"` + filepath.ToSlash(filepath.Join(storage, "sub")) + `"}]`, "overlaps with storage_dir"},
		{"overlap storage parent", `[{"name":"ext","path":"` + filepath.ToSlash(tmp) + `"}]`, "overlaps with storage_dir"},
		{"overlap data child", `[{"name":"ext","path":"` + filepath.ToSlash(filepath.Join(data, "thumbs")) + `"}]`, "overlaps with data_dir"},
		{"overlap each other", `[{"name":"a","path":"` + filepath.ToSlash(extA) + `"},{"name":"b","path":"` + filepath.ToSlash(filepath.Join(extA, "nested")) + `"}]`, "overlaps with external_libraries[a]"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeCfg(strings.ReplaceAll(tc.name, " ", "_")+".json", `{`+baseFields+`,"external_libraries":`+tc.libs+`}`)
			_, err := Load(p, false)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}

func TestLoadExternalDomainValidation(t *testing.T) {
	tmp := t.TempDir()
	writeCfg := func(name, content string) string {
		t.Helper()
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	okCases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"whitespace", "   ", ""},
		{"https with trailing slash", "https://photo.example.com/", "https://photo.example.com"},
		{"HTTPS upper normalized", "HTTPS://photo.example.com///", "https://photo.example.com"},
		{"http with port", "http://192.168.1.10:2283/", "http://192.168.1.10:2283"},
		{"subpath trimmed", "https://example.com/photos/", "https://example.com/photos"},
	}
	for _, tc := range okCases {
		t.Run("ok_"+tc.name, func(t *testing.T) {
			p := writeCfg("ext_ok_"+strings.ReplaceAll(tc.name, " ", "_")+".json", `{"external_domain":"`+tc.raw+`"}`)
			cfg, err := Load(p, false)
			if err != nil {
				t.Fatalf("expected valid external_domain %q, got %v", tc.raw, err)
			}
			if cfg.ExternalDomain != tc.want {
				t.Fatalf("got %q, want %q", cfg.ExternalDomain, tc.want)
			}
		})
	}

	badCases := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{"ftp scheme", "ftp://photo.example.com", "scheme must be http or https"},
		{"missing scheme", "photo.example.com", "scheme must be http or https"},
		{"missing host", "https:///photos", "host is required"},
		{"query string", "https://photo.example.com?foo=bar", "query string is not allowed"},
		{"empty query", "https://photo.example.com?", "query string is not allowed"},
		{"fragment", "https://photo.example.com#frag", "fragment is not allowed"},
		{"userinfo", "https://user:pass@photo.example.com", "userinfo is not allowed"},
	}
	for _, tc := range badCases {
		t.Run("bad_"+tc.name, func(t *testing.T) {
			p := writeCfg("ext_bad_"+strings.ReplaceAll(tc.name, " ", "_")+".json", `{"external_domain":"`+tc.raw+`"}`)
			if _, err := Load(p, false); err == nil {
				t.Fatalf("expected error containing %q for %q, got nil", tc.wantSub, tc.raw)
			} else if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}

func TestLoadMapValidation(t *testing.T) {
	tmp := t.TempDir()
	writeCfg := func(name, content string) string {
		t.Helper()
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Default omitted map is disabled with empty URLs.
	cfg, err := Load(writeCfg("map_default.json", `{}`), false)
	if err != nil {
		t.Fatalf("load default map: %v", err)
	}
	if cfg.Map.Enabled || cfg.Map.LightStyle != "" || cfg.Map.DarkStyle != "" || cfg.Map.TileURL != "" {
		t.Fatalf("unexpected default map config: %+v", cfg.Map)
	}

	// Enabled with empty URLs fills open-source defaults.
	cfg, err = Load(writeCfg("map_enabled_defaults.json", `{"map":{"enabled":true}}`), false)
	if err != nil {
		t.Fatalf("load enabled default map: %v", err)
	}
	if !cfg.Map.Enabled ||
		cfg.Map.LightStyle != DefaultMapLightStyle ||
		cfg.Map.DarkStyle != DefaultMapDarkStyle ||
		cfg.Map.TileURL != DefaultMapTileURL {
		t.Fatalf("expected default open-source map URLs, got %+v", cfg.Map)
	}

	// Enabled with custom URLs preserves them verbatim.
	customJSON := `{"map":{"enabled":true,"light_style":"https://maps.example.com/light.json","dark_style":"https://maps.example.com/dark.json","tile_url":"http://127.0.0.1:8080/tiles/{z}/{x}/{y}.png"}}`
	cfg, err = Load(writeCfg("map_custom.json", customJSON), false)
	if err != nil {
		t.Fatalf("load custom map: %v", err)
	}
	if cfg.Map.LightStyle != "https://maps.example.com/light.json" ||
		cfg.Map.DarkStyle != "https://maps.example.com/dark.json" ||
		cfg.Map.TileURL != "http://127.0.0.1:8080/tiles/{z}/{x}/{y}.png" {
		t.Fatalf("unexpected custom map config: %+v", cfg.Map)
	}

	// Disabled with valid URLs loads cleanly, while EffectiveMapConfig clears them.
	disabledValid := `{"map":{"enabled":false,"light_style":"https://maps.example.com/light.json","tile_url":"https://tiles.example.com/{z}/{x}/{y}.png"}}`
	cfg, err = Load(writeCfg("map_disabled_valid.json", disabledValid), false)
	if err != nil {
		t.Fatalf("load disabled valid map: %v", err)
	}
	eff := cfg.EffectiveMapConfig()
	if eff.Enabled || eff.LightStyle != "" || eff.DarkStyle != "" || eff.TileURL != "" {
		t.Fatalf("EffectiveMapConfig must clear URLs when disabled, got %+v", eff)
	}

	// Invalid URLs fail even when enabled is false.
	badCases := []struct {
		name    string
		body    string
		wantSub string
	}{
		{"light ftp", `{"map":{"enabled":false,"light_style":"ftp://maps.example.com/style.json"}}`, "scheme must be http or https"},
		{"dark no scheme", `{"map":{"enabled":true,"dark_style":"maps.example.com/dark.json"}}`, "scheme must be http or https"},
		{"tile missing host", `{"map":{"enabled":true,"tile_url":"https:///{z}/{x}/{y}.png"}}`, "host is required"},
		{"tile userinfo", `{"map":{"enabled":true,"tile_url":"https://user:pass@tiles.example.com/{z}/{x}/{y}.png"}}`, "userinfo is not allowed"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeCfg("map_bad_"+strings.ReplaceAll(tc.name, " ", "_")+".json", tc.body), false)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}

func TestLoadPasskeyValidation(t *testing.T) {
	tmp := t.TempDir()
	writeCfg := func(name, content string) string {
		t.Helper()
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Default omitted passkey is disabled.
	cfg, err := Load(writeCfg("pk_default.json", `{}`), false)
	if err != nil {
		t.Fatalf("load default passkey: %v", err)
	}
	if cfg.Passkey.Enabled || cfg.Passkey.Domain != "" || len(cfg.Passkey.AdditionalDomains) != 0 {
		t.Fatalf("unexpected default passkey config: %+v", cfg.Passkey)
	}

	// Enabled with primary + additional domains normalizes case, default ports, trailing slash, and duplicates.
	okJSON := `{"passkey":{"enabled":true,"domain":"HTTPS://Photo.Example.com:443/","additional_domains":["https://photo2.example.com/","https://photo.example.com","http://localhost:8080/"]}}`
	cfg, err = Load(writeCfg("pk_ok.json", okJSON), false)
	if err != nil {
		t.Fatalf("load valid passkey: %v", err)
	}
	if !cfg.Passkey.Enabled || cfg.Passkey.Domain != "https://photo.example.com" {
		t.Fatalf("unexpected normalized passkey domain: %+v", cfg.Passkey)
	}
	gotAllowed := cfg.Passkey.AllowedOrigins()
	wantAllowed := []string{"https://photo.example.com", "https://photo2.example.com", "http://localhost:8080"}
	if strings.Join(gotAllowed, ",") != strings.Join(wantAllowed, ",") {
		t.Fatalf("AllowedOrigins = %v, want %v", gotAllowed, wantAllowed)
	}

	badCases := []struct {
		name    string
		body    string
		wantSub string
	}{
		{"missing domain", `{"passkey":{"enabled":true}}`, "origin is required"},
		{"http non-localhost", `{"passkey":{"enabled":true,"domain":"http://photo.example.com"}}`, "http is only allowed for localhost"},
		{"http loopback ip", `{"passkey":{"enabled":true,"domain":"http://127.0.0.1:8080"}}`, "http is only allowed for localhost"},
		{"ftp scheme", `{"passkey":{"enabled":true,"domain":"ftp://photo.example.com"}}`, "scheme must be https"},
		{"path disallowed", `{"passkey":{"enabled":true,"domain":"https://photo.example.com/photos"}}`, "path is not allowed"},
		{"query disallowed", `{"passkey":{"enabled":true,"domain":"https://photo.example.com?a=1"}}`, "query string is not allowed"},
		{"fragment disallowed", `{"passkey":{"enabled":true,"domain":"https://photo.example.com#top"}}`, "fragment is not allowed"},
		{"userinfo disallowed", `{"passkey":{"enabled":true,"domain":"https://u:p@photo.example.com"}}`, "userinfo is not allowed"},
		{"bad additional domain", `{"passkey":{"enabled":true,"domain":"https://photo.example.com","additional_domains":["http://other.example.com"]}}`, "additional_domains[0]"},
		{"empty additional domain", `{"passkey":{"enabled":true,"domain":"https://photo.example.com","additional_domains":[""]}}`, "additional_domains[0]"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeCfg("pk_bad_"+strings.ReplaceAll(tc.name, " ", "_")+".json", tc.body), false)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}
