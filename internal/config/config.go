// Package config manages CLI profiles, environment overrides, and credential storage.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

// DefaultBaseURL is the default Answerbit API endpoint and may be overridden at build time
// via -ldflags "-X github.com/answerbit-ai/answerbit-cli/internal/config.DefaultBaseURL=...".
var DefaultBaseURL = "https://answerbit.qq.com"

const (
	// DefaultProfile is the fallback profile name when none is configured.
	DefaultProfile = "default"

	// EnvConfigDir overrides the directory used for config and local CLI state.
	EnvConfigDir = "ANSWERBIT_CONFIG_DIR"
	// EnvProfile overrides the active profile name.
	EnvProfile = "ANSWERBIT_PROFILE"
	// EnvBaseURL overrides the API base URL.
	EnvBaseURL = "ANSWERBIT_BASE_URL"
	// EnvAPIKey provides an OpenAPI key without reading the profile file.
	EnvAPIKey = "ANSWERBIT_API_KEY"
	// EnvOAuthToken provides an OAuth 2.1 Bearer access token exclusively for /mcp.
	EnvOAuthToken = "ANSWERBIT_OAUTH_TOKEN"
	// EnvRunnerToken provides a device-level Runner token exclusively for /runner/v1/*.
	EnvRunnerToken = "ANSWERBIT_RUNNER_TOKEN"
	// EnvBrandID provides a default brand ID when --brand is omitted.
	EnvBrandID = "ANSWERBIT_BRAND_ID"

	configFileName = "config.json"
	dirPerm        = 0o700
	filePerm       = 0o600
)

var profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// File is the on-disk JSON layout of the Answerbit CLI configuration.
type File struct {
	CurrentProfile string              `json:"current_profile,omitempty"`
	Profiles       map[string]*Profile `json:"profiles,omitempty"`
}

// OAuthCredentials stores OAuth 2.1 tokens and metadata exclusively for Answerbit /mcp.
// They are strictly isolated from OpenAPI keys used for /api/v1/*.
type OAuthCredentials struct {
	AccessToken           string    `json:"access_token,omitempty"`
	RefreshToken          string    `json:"refresh_token,omitempty"`
	TokenType             string    `json:"token_type,omitempty"`
	Scope                 string    `json:"scope,omitempty"`
	ExpiresAt             time.Time `json:"expires_at,omitempty"`
	ClientID              string    `json:"client_id,omitempty"`
	RedirectURI           string    `json:"redirect_uri,omitempty"`
	Issuer                string    `json:"issuer,omitempty"`
	Resource              string    `json:"resource,omitempty"`
	AuthorizationEndpoint string    `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string    `json:"token_endpoint,omitempty"`
	RegistrationEndpoint  string    `json:"registration_endpoint,omitempty"`
}

// Clone returns a shallow copy of the OAuth credentials, or nil if c is nil.
func (c *OAuthCredentials) Clone() *OAuthCredentials {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

// IsExpired reports whether the access token is expired or within skew of expiry.
func (c *OAuthCredentials) IsExpired(now time.Time, skew time.Duration) bool {
	if c == nil || strings.TrimSpace(c.AccessToken) == "" {
		return true
	}
	if c.ExpiresAt.IsZero() {
		return false
	}
	return !c.ExpiresAt.After(now.Add(skew))
}

// Profile stores per-environment connection, OpenAPI key, and OAuth credential settings.
type Profile struct {
	BaseURL        string            `json:"base_url,omitempty"`
	APIKey         string            `json:"api_key,omitempty"`
	RunnerToken    string            `json:"runner_token,omitempty"`
	DefaultBrandID string            `json:"default_brand_id,omitempty"`
	OAuth          *OAuthCredentials `json:"oauth,omitempty"`
}

// Resolved holds effective runtime settings after merging flags, env vars, and profile values.
type Resolved struct {
	Profile           string
	BaseURL           string
	BaseURLSource     string
	APIKey            string
	APIKeySource      string
	RunnerToken       string
	RunnerTokenSource string
	OAuth             *OAuthCredentials
	OAuthSource       string
	DefaultBrandID    string
	BrandSource       string
}

// Overrides carries explicit CLI flag values that take precedence over env and config files.
type Overrides struct {
	Profile     string
	BaseURL     string
	APIKey      string
	RunnerToken string
	OAuthToken  string
	BrandID     string
}

// Store reads and writes configuration inside a single config directory.
type Store struct {
	dir string
}

// DefaultDir resolves the config directory using ANSWERBIT_CONFIG_DIR, XDG_CONFIG_HOME, or ~/.config.
func DefaultDir() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv(EnvConfigDir)); explicit != "" {
		return explicit, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "answerbit"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory: %w", err)
	}
	return filepath.Join(home, ".config", "answerbit"), nil
}

// NewStore creates a Store backed by dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// Dir returns the store root directory.
func (s *Store) Dir() string {
	return s.dir
}

// Path returns the full path to config.json.
func (s *Store) Path() string {
	return filepath.Join(s.dir, configFileName)
}

// Load reads config.json, returning an initialized empty File if it does not exist yet.
func (s *Store) Load() (*File, error) {
	data, err := os.ReadFile(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return &File{
			CurrentProfile: DefaultProfile,
			Profiles:       make(map[string]*Profile),
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", s.Path(), err)
	}
	var cfg File
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", s.Path(), err)
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]*Profile)
	}
	if cfg.CurrentProfile == "" {
		cfg.CurrentProfile = DefaultProfile
	}
	return &cfg, nil
}

// Save writes cfg atomically with 0600 permissions inside a 0700 directory.
func (s *Store) Save(cfg *File) error {
	return fsutil.WriteJSONAtomic(s.Path(), cfg, dirPerm, filePerm)
}

// SaveProfileOAuth persists updated OAuth credentials for profileName without disturbing
// any saved OpenAPI key or default brand on that profile.
func (s *Store) SaveProfileOAuth(profileName, baseURL string, creds *OAuthCredentials) error {
	if err := ValidateProfileName(profileName); err != nil {
		return err
	}
	cfg, err := s.Load()
	if err != nil {
		return err
	}
	prof := cfg.Profiles[profileName]
	if prof == nil {
		prof = &Profile{}
		cfg.Profiles[profileName] = prof
	}
	if strings.TrimSpace(baseURL) != "" {
		normalized, err := NormalizeBaseURL(baseURL)
		if err != nil {
			return err
		}
		prof.BaseURL = normalized
	}
	prof.OAuth = creds.Clone()
	return s.Save(cfg)
}

// Resolve merges flag overrides, environment variables, saved profile values, and defaults.
func (s *Store) Resolve(ov Overrides) (Resolved, error) {
	cfg, err := s.Load()
	if err != nil {
		return Resolved{}, err
	}
	profileName := firstNonEmpty(
		strings.TrimSpace(ov.Profile),
		strings.TrimSpace(os.Getenv(EnvProfile)),
		strings.TrimSpace(cfg.CurrentProfile),
		DefaultProfile,
	)
	if err := ValidateProfileName(profileName); err != nil {
		return Resolved{}, err
	}
	prof := cfg.Profiles[profileName]
	if prof == nil {
		prof = &Profile{}
	}

	res := Resolved{Profile: profileName}

	switch {
	case strings.TrimSpace(ov.BaseURL) != "":
		res.BaseURL = strings.TrimSpace(ov.BaseURL)
		res.BaseURLSource = "flag"
	case strings.TrimSpace(os.Getenv(EnvBaseURL)) != "":
		res.BaseURL = strings.TrimSpace(os.Getenv(EnvBaseURL))
		res.BaseURLSource = "env:" + EnvBaseURL
	case strings.TrimSpace(prof.BaseURL) != "":
		res.BaseURL = strings.TrimSpace(prof.BaseURL)
		res.BaseURLSource = "profile:" + profileName
	default:
		res.BaseURL = DefaultBaseURL
		res.BaseURLSource = "default"
	}
	normalized, err := NormalizeBaseURL(res.BaseURL)
	if err != nil {
		return Resolved{}, err
	}
	res.BaseURL = normalized

	switch {
	case strings.TrimSpace(ov.APIKey) != "":
		res.APIKey = strings.TrimSpace(ov.APIKey)
		res.APIKeySource = "flag"
	case strings.TrimSpace(os.Getenv(EnvAPIKey)) != "":
		res.APIKey = strings.TrimSpace(os.Getenv(EnvAPIKey))
		res.APIKeySource = "env:" + EnvAPIKey
	case strings.TrimSpace(prof.APIKey) != "":
		res.APIKey = strings.TrimSpace(prof.APIKey)
		res.APIKeySource = "profile:" + profileName
	}

	switch {
	case strings.TrimSpace(ov.RunnerToken) != "":
		res.RunnerToken = strings.TrimSpace(ov.RunnerToken)
		res.RunnerTokenSource = "flag"
	case strings.TrimSpace(os.Getenv(EnvRunnerToken)) != "":
		res.RunnerToken = strings.TrimSpace(os.Getenv(EnvRunnerToken))
		res.RunnerTokenSource = "env:" + EnvRunnerToken
	case strings.TrimSpace(prof.RunnerToken) != "":
		res.RunnerToken = strings.TrimSpace(prof.RunnerToken)
		res.RunnerTokenSource = "profile:" + profileName
	}

	switch {
	case strings.TrimSpace(ov.OAuthToken) != "":
		res.OAuth = &OAuthCredentials{AccessToken: strings.TrimSpace(ov.OAuthToken)}
		res.OAuthSource = "flag"
	case strings.TrimSpace(os.Getenv(EnvOAuthToken)) != "":
		res.OAuth = &OAuthCredentials{AccessToken: strings.TrimSpace(os.Getenv(EnvOAuthToken))}
		res.OAuthSource = "env:" + EnvOAuthToken
	case prof.OAuth != nil && (strings.TrimSpace(prof.OAuth.AccessToken) != "" ||
		strings.TrimSpace(prof.OAuth.RefreshToken) != ""):
		res.OAuth = prof.OAuth.Clone()
		res.OAuthSource = "profile:" + profileName
	}

	switch {
	case strings.TrimSpace(ov.BrandID) != "":
		res.DefaultBrandID = strings.TrimSpace(ov.BrandID)
		res.BrandSource = "flag"
	case strings.TrimSpace(os.Getenv(EnvBrandID)) != "":
		res.DefaultBrandID = strings.TrimSpace(os.Getenv(EnvBrandID))
		res.BrandSource = "env:" + EnvBrandID
	case strings.TrimSpace(prof.DefaultBrandID) != "":
		res.DefaultBrandID = strings.TrimSpace(prof.DefaultBrandID)
		res.BrandSource = "profile:" + profileName
	}

	return res, nil
}

// ProfileNames returns sorted profile names present in cfg.
func (f *File) ProfileNames() []string {
	names := make([]string, 0, len(f.Profiles))
	for name := range f.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ValidateProfileName verifies that name is safe for config keys and filesystem paths.
func ValidateProfileName(name string) error {
	if !profileNamePattern.MatchString(name) {
		return fmt.Errorf("invalid profile name %q: use letters, digits, '.', '_', or '-'", name)
	}
	return nil
}

// NormalizeBaseURL validates an HTTP(S) base URL and trims any trailing slash.
func NormalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid base URL %q: %w", trimmed, err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("invalid base URL %q: scheme (http/https) and host are required", trimmed)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// MaskSecret redacts a secret for safe display in status output and logs.
func MaskSecret(secret string) string {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) <= 12 {
		return "****"
	}
	return trimmed[:6] + "..." + trimmed[len(trimmed)-4:]
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
