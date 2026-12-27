package handler_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"inventory_backend/internal/config"
	"inventory_backend/internal/handler"
	"inventory_backend/internal/models"
	"inventory_backend/internal/service"

	"github.com/gin-gonic/gin"
)

type downUserRepo struct{ *mockUserRepo }

func (downUserRepo) GetByEmail(string) (*models.User, error) {
	return nil, errors.New("connection refused")
}

// A database outage is a 500 and must not use up the per-account login attempts.
func TestLoginDatabaseErrorCostsNoAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := service.NewAuthService(downUserRepo{&mockUserRepo{}}, &mockSettingsRepo{}, &config.Config{JWTSecret: "s"})
	r := gin.New()
	r.POST("/login", handler.NewAuthHandler(svc).Login)
	for i := 0; i < 15; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(`{"email":"a@example.com","password":"x"}`))
		r.ServeHTTP(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("attempt %d: status %d %s", i, w.Code, w.Body.String())
		}
	}
}
