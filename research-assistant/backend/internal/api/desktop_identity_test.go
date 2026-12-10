package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"research-assistant-backend/internal/models"
	"research-assistant-backend/internal/store"
)

func TestDesktopIdentityKeepsLegacyPlanOwnerAcrossBackendTokens(t *testing.T) {
	t.Setenv("RA_DESKTOP_IDENTITY_PATH", filepath.Join(t.TempDir(), "desktop-owner"))
	t.Setenv("RA_DESKTOP_LEGACY_OWNER_ID", "")
	t.Setenv("APP_ADDR", "127.0.0.1:31700")
	t.Setenv("REQUIRE_API_AUTH", "true")
	t.Setenv("IDENTITY_COOKIE_SECRET", "test-cookie-signing-key")
	plans := store.NewMemoryPlanStore()
	if err := plans.SavePlan(&models.PlanGraph{ID: "old-plan", OwnerID: "legacy-owner"}); err != nil {
		t.Fatal(err)
	}

	for _, token := range []string{"first-token", "second-token"} {
		t.Setenv("API_AUTH_TOKEN", token)
		engine := gin.New()
		group := engine.Group("/api", APIAuthMiddleware())
		registerDesktopIdentity(group, plans, nil)
		runtime := newPlanRuntime(nil, plans, nil, nil)
		group.GET("/plans/:id", runtime.getPlan)

		anonymous := httptest.NewRecorder()
		engine.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/api/plans/old-plan", nil))
		if anonymous.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous status = %d", anonymous.Code)
		}
		authenticated := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/plans/old-plan", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("X-User-Id", "different-owner")
		request.AddCookie(&http.Cookie{Name: anonUserCookieName, Value: "different-owner.invalid"})
		engine.ServeHTTP(authenticated, request)
		if authenticated.Code != http.StatusOK || !strings.Contains(authenticated.Body.String(), "old-plan") {
			t.Fatalf("persisted owner cannot read old plan: %d %s", authenticated.Code, authenticated.Body.String())
		}
	}
}

func TestDesktopIdentityDoesNotMergeAmbiguousLegacyOwners(t *testing.T) {
	plans := store.NewMemoryPlanStore()
	for _, id := range []string{"first-owner", "second-owner"} {
		if err := plans.SavePlan(&models.PlanGraph{ID: id, OwnerID: id}); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "desktop-owner")
	owner, err := loadDesktopOwner(path, "", plans)
	if err != nil || owner == "" || owner == "first-owner" || owner == "second-owner" {
		t.Fatalf("ambiguous owner selection = %q, %v", owner, err)
	}
	selected, err := loadDesktopOwner(path, "first-owner", plans)
	if err != nil || selected != "first-owner" {
		t.Fatalf("explicit owner = %q, %v", selected, err)
	}
	if _, err := loadDesktopOwner(path, "unknown-owner", plans); err == nil {
		t.Fatal("unknown selected owner was accepted")
	}
	reopened, err := loadDesktopOwner(path, "", plans)
	if err != nil || reopened != owner {
		t.Fatalf("default owner after recovery = %q, %v", reopened, err)
	}
}

func TestDesktopIdentityRejectsNonLoopbackConfiguration(t *testing.T) {
	t.Setenv("RA_DESKTOP_IDENTITY_PATH", filepath.Join(t.TempDir(), "desktop-owner"))
	t.Setenv("APP_ADDR", "0.0.0.0:31700")
	t.Setenv("API_AUTH_TOKEN", "auth-token")
	t.Setenv("REQUIRE_API_AUTH", "true")
	t.Setenv("IDENTITY_COOKIE_SECRET", "test-cookie-signing-key")
	engine := gin.New()
	group := engine.Group("/api", APIAuthMiddleware())
	registerDesktopIdentity(group, store.NewMemoryPlanStore(), nil)
	group.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("desktop backend exposed on a non-loopback listener: %d", response.Code)
	}
}
