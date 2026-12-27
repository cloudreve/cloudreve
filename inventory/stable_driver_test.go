package inventory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestStabilizeDBContextDetachesGinContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, engine := gin.CreateTestContext(w)
	engine.ContextWithFallback = true
	c.Request = httptest.NewRequest(http.MethodGet, "/thumb", nil)
	c.Set("uid", 7)

	stable := stabilizeDBContext(c)
	if stable == c {
		t.Fatal("gin context was passed through without detaching")
	}
	if got := stable.Value("uid"); got != 7 {
		t.Fatalf("detached context lost request values: %v", got)
	}

	wrapped := context.WithValue(c, "load-group", true)
	stableWrapped := stabilizeDBContext(wrapped)
	if got := stableWrapped.Value("load-group"); got != true {
		t.Fatalf("detached context lost wrapped values: %v", got)
	}
	if got := stableWrapped.Value("uid"); got != 7 {
		t.Fatalf("detached wrapped context lost gin values: %v", got)
	}

	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/next", nil))
	if err := stable.Err(); err != nil && err != context.Canceled {
		t.Fatalf("detached context became unusable after reuse: %v", err)
	}
	if err := stableWrapped.Err(); err != nil && err != context.Canceled {
		t.Fatalf("detached wrapped context became unusable after reuse: %v", err)
	}
}

func TestStabilizeDBContextLeavesStandardContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), "k", "v")
	if got := stabilizeDBContext(ctx); got != ctx {
		t.Fatal("standard context should be unchanged")
	}
	if got := stabilizeDBContext(nil); got == nil {
		t.Fatal("nil context should become a usable background context")
	}
}
