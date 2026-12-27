// Package oauth implements OAuth 2.1 discovery, dynamic client registration, PKCE S256 login,
// and token refresh for Answerbit's /mcp endpoint.
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
)

const (
	pkceVerifierBytes = 32
	oauthStateBytes   = 24
)

// PKCE holds a Proof Key for Code Exchange (RFC 7636) verifier/challenge pair using S256.
type PKCE struct {
	Verifier  string
	Challenge string
	Method    string
}

// GeneratePKCE creates a cryptographically random S256 PKCE verifier and challenge.
func GeneratePKCE() (PKCE, error) {
	buf := make([]byte, pkceVerifierBytes)
	if _, err := rand.Read(buf); err != nil {
		return PKCE{}, fmt.Errorf("generate PKCE verifier: %w", err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return PKCE{
		Verifier:  verifier,
		Challenge: challenge,
		Method:    "S256",
	}, nil
}

// GenerateState creates a random opaque OAuth state token for CSRF protection.
func GenerateState() (string, error) {
	buf := make([]byte, oauthStateBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate OAuth state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// ParseCallbackInput extracts an authorization code from either a full redirect callback URL
// (verifying state and OAuth error parameters) or a bare authorization code pasted in remote mode.
func ParseCallbackInput(raw, expectedState string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("empty callback input")
	}

	if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "code=") || strings.Contains(trimmed, "error=") {
		rawURL := trimmed
		if !strings.Contains(rawURL, "://") {
			if strings.HasPrefix(rawURL, "/") {
				rawURL = "http://localhost" + rawURL
			} else {
				rawURL = "http://localhost/callback?" + strings.TrimPrefix(rawURL, "?")
			}
		}
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return "", fmt.Errorf("parse callback URL: %w", err)
		}
		q := parsed.Query()
		if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
			desc := strings.TrimSpace(q.Get("error_description"))
			if desc != "" {
				return "", fmt.Errorf("authorization failed (%s): %s", errCode, desc)
			}
			return "", fmt.Errorf("authorization failed: %s", errCode)
		}
		if expectedState != "" {
			gotState := strings.TrimSpace(q.Get("state"))
			if gotState == "" {
				return "", fmt.Errorf("callback URL is missing state parameter")
			}
			if gotState != expectedState {
				return "", fmt.Errorf("OAuth state mismatch; aborting login")
			}
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			return "", fmt.Errorf("callback URL is missing code parameter")
		}
		return code, nil
	}

	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("invalid authorization code")
	}
	return trimmed, nil
}
