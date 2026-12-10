package api

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"research-assistant-backend/internal/store"
)

// registerDesktopIdentity activates a single Windows profile only for the
// loopback backend launched by the desktop supervisor. The desktop proxy
// authenticates its own WebView before forwarding the rotating API token.
func registerDesktopIdentity(group *gin.RouterGroup, planStore store.PlanStore, planLoadErr error) {
	path := strings.TrimSpace(os.Getenv("RA_DESKTOP_IDENTITY_PATH"))
	if path == "" {
		return
	}
	token := strings.TrimSpace(os.Getenv("API_AUTH_TOKEN"))
	host, _, addrErr := net.SplitHostPort(strings.TrimSpace(os.Getenv("APP_ADDR")))
	var owner string
	initErr := planLoadErr
	if addrErr != nil || !net.ParseIP(host).IsLoopback() || token == "" ||
		!strings.EqualFold(strings.TrimSpace(os.Getenv("REQUIRE_API_AUTH")), "true") ||
		strings.TrimSpace(os.Getenv("IDENTITY_COOKIE_SECRET")) == "" {
		initErr = fmt.Errorf("desktop identity requires an authenticated loopback backend and a cookie signing key")
	}
	if initErr == nil {
		owner, initErr = loadDesktopOwner(path, strings.TrimSpace(os.Getenv("RA_DESKTOP_LEGACY_OWNER_ID")), planStore)
	}
	if initErr != nil {
		log.Printf("desktop identity initialization failed: %v", initErr)
	}
	group.Use(func(c *gin.Context) {
		if initErr != nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "could not load the local desktop profile"})
			return
		}
		if c.Request.URL.Path != "/api/health" {
			provided := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "desktop backend authentication required"})
				return
			}
			c.Set(resolvedUserContextKey, owner)
		}
		c.Next()
	})
}

func loadDesktopOwner(path, selected string, planStore store.PlanStore) (string, error) {
	stored, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("read desktop profile: %w", err)
	}
	owner := strings.TrimSpace(string(stored))
	if err == nil && (owner == "" || owner != sanitizeIdentityValue(owner)) {
		return "", fmt.Errorf("invalid desktop profile owner")
	}
	if owner != "" && selected == "" {
		return owner, nil
	}

	// The exclusive desktop installation already controls this local plan
	// store. Determine its legacy owners from durable data, never a request.
	source, ok := planStore.(store.PlanSummarySource)
	if !ok {
		return "", fmt.Errorf("desktop profile requires a plan store with owner summaries")
	}
	plans, err := source.ListPlanSummaries()
	if err != nil {
		return "", fmt.Errorf("read legacy plan owners: %w", err)
	}
	owners := make(map[string]struct{})
	for _, plan := range plans {
		id := plan.OwnerID
		if id != "" && id == sanitizeIdentityValue(id) {
			owners[id] = struct{}{}
		}
	}
	if selected != "" {
		if _, exists := owners[selected]; !exists && selected != owner {
			return "", fmt.Errorf("selected desktop owner has no local plans")
		}
		return selected, nil
	}

	switch len(owners) {
	case 1:
		for id := range owners {
			owner = id
		}
	case 0:
		owner = uuid.NewString()
	default:
		ids := make([]string, 0, len(owners))
		for id := range owners {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		log.Printf("desktop data has multiple legacy plan owners (%s); set RA_DESKTOP_LEGACY_OWNER_ID for a recovery launch", strings.Join(ids, ", "))
		owner = uuid.NewString()
	}
	if err := saveDesktopOwner(path, owner); err != nil {
		return "", fmt.Errorf("save desktop profile: %w", err)
	}
	return owner, nil
}

func saveDesktopOwner(path, owner string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".desktop-owner-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(owner + "\n")
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if closeErr := file.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return writeErr
	}
	// The supervisor holds its per-installation lock before launching this
	// process, so there is only one writer of the desktop profile.
	return os.Rename(file.Name(), path)
}
