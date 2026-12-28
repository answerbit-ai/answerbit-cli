package localagent

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// MinVersions defines the minimum required CLI version for protocol stability,
// aligned with Multica's verified protocol baselines.
var MinVersions = map[string]string{
	ProviderClaude:      "2.0.0",   // stream-json + --permission-mode bypassPermissions
	ProviderCodex:       "0.100.0", // codex app-server --listen stdio:// JSON-RPC protocol
	ProviderAntigravity: "1.1.10",  // --output-format stream-json + --log-file conversation id
}

var semverRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

type semver struct {
	major int
	minor int
	patch int
}

func parseSemver(raw string) (semver, error) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 4 {
		return semver{}, fmt.Errorf("no semver in %q", raw)
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return semver{}, fmt.Errorf("invalid semver in %q", raw)
	}
	return semver{major: major, minor: minor, patch: patch}, nil
}

func compareSemver(a, b semver) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	return 0
}

// CheckMinVersion verifies whether detected meets MinVersions[provider].
// Providers without a minimum floor always pass.
func CheckMinVersion(provider, detected string) (ok bool, minRequired string) {
	minRequired, hasMin := MinVersions[provider]
	if !hasMin {
		return true, ""
	}
	got, err := parseSemver(detected)
	if err != nil {
		return false, minRequired
	}
	floor, err := parseSemver(minRequired)
	if err != nil {
		return true, minRequired
	}
	return compareSemver(got, floor) >= 0, minRequired
}

// scrubbedEnv returns os.Environ() with any matching exact keys or key prefixes removed.
func scrubbedEnv(exactKeys []string, prefixes []string) []string {
	exact := make(map[string]struct{}, len(exactKeys))
	for _, k := range exactKeys {
		exact[k] = struct{}{}
	}
	raw := os.Environ()
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		key, _, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if _, drop := exact[key]; drop {
			continue
		}
		dropped := false
		for _, p := range prefixes {
			if strings.HasPrefix(key, p) {
				dropped = true
				break
			}
		}
		if !dropped {
			out = append(out, entry)
		}
	}
	return out
}
