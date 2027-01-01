package daemon

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const AdminTokenFile = "admin-token"

var adminTokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{32,}$`)

func adminTokenPath(home string) string { return filepath.Join(home, AdminTokenFile) }

func validAdminToken(token string) bool {
	return adminTokenShape.MatchString(token) && !strings.HasPrefix(token, core.TokenPrefix)
}

func EnsureAdminToken(home string) (string, error) {
	if err := core.EnsureHome(home); err != nil {
		return "", err
	}
	if existing := ReadAdminToken(home); existing != "" {
		return existing, os.Chmod(adminTokenPath(home), 0o600)
	}
	token := core.RandomString(32)
	for !validAdminToken(token) {
		token = core.RandomString(32)
	}
	return token, core.WritePrivate(adminTokenPath(home), []byte(token+"\n"))
}

func ReadAdminToken(home string) string {
	raw, err := os.ReadFile(adminTokenPath(home))
	if err != nil {
		return ""
	}
	token := strings.TrimSpace(string(raw))
	if !validAdminToken(token) {
		return ""
	}
	return token
}

func bearerMatchesAdmin(presented, admin string) bool {
	matches := core.SecretEqual(presented, admin)
	return matches && !strings.HasPrefix(presented, core.TokenPrefix) && validAdminToken(admin)
}
