package handler

import (
	"net/http"
	"net/url"

	"inventory_backend/internal/middleware"
	"inventory_backend/internal/service"

	"github.com/gin-gonic/gin"
)

type CategoryHandler struct {
	categoryService service.CategoryService
}

func NewCategoryHandler(categoryService service.CategoryService) *CategoryHandler {
	return &CategoryHandler{categoryService: categoryService}
}

type CreateCategoryRequest struct {
	Name string `json:"name" binding:"required"`
}

func (h *CategoryHandler) List(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	categories, err := h.categoryService.List(userID)
	if err != nil {
		fail(c, "INTERNAL_ERROR", err)
		return
	}

	SendSuccess(c, http.StatusOK, categories, "")
}

func (h *CategoryHandler) Create(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	var req CreateCategoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	cat, err := h.categoryService.Create(userID, req.Name)
	if err != nil {
		fail(c, "CREATE_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusCreated, cat, "Category created successfully")
}

func (h *CategoryHandler) Delete(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	name := c.Param("name")
	// The router matched on RawPath (see SetupRouter), so the value is still escaped.
	if c.Request.URL.RawPath != "" {
		decoded, err := url.PathUnescape(name)
		if err != nil {
			SendError(c, http.StatusBadRequest, "INVALID_INPUT", "Invalid category name", nil)
			return
		}
		name = decoded
	}
	if name == "" {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", "Category name is required", nil)
		return
	}

	err := h.categoryService.Delete(userID, name)
	if err != nil {
		fail(c, "DELETE_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusOK, gin.H{"deleted": name}, "Category deleted successfully")
}
