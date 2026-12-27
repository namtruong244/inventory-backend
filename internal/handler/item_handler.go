package handler

import (
	"net/http"
	"strconv"

	"inventory_backend/internal/middleware"
	"inventory_backend/internal/models"
	"inventory_backend/internal/repository"
	"inventory_backend/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// maxPageLimit caps client-requested page size.
const maxPageLimit = 200

type ItemHandler struct {
	itemService service.ItemService
}

func NewItemHandler(itemService service.ItemService) *ItemHandler {
	return &ItemHandler{itemService: itemService}
}

type MoveItemRequest struct {
	TargetBoxID uuid.UUID `json:"targetBoxId" binding:"required"`
}

// UpdateQuantityRequest carries exactly one of Quantity (absolute) or Delta (relative, atomic).
type UpdateQuantityRequest struct {
	Quantity *float64 `json:"quantity" binding:"omitempty,gte=0"`
	Delta    *float64 `json:"delta"`
	// Reason: restock, consume, damaged, lost, correction or adjust (default).
	Reason string `json:"reason"`
	Note   string `json:"note"`
	// IdempotencyKey (delta only): a repeated key is applied once, so a replayed request
	// does not add the delta twice.
	IdempotencyKey string `json:"idempotencyKey"`
}

func (h *ItemHandler) List(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	filter := repository.ItemFilter{
		Q:        c.Query("q"),
		Category: c.Query("category"),
		Status:   c.Query("status"),
	}

	if boxIDStr := c.Query("boxId"); boxIDStr != "" {
		parsed, err := uuid.Parse(boxIDStr)
		if err != nil {
			SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid boxId format", nil)
			return
		}
		filter.BoxID = &parsed
	}

	if lowStockStr := c.Query("isLowStock"); lowStockStr != "" {
		val := lowStockStr == "true"
		filter.IsLowStock = &val
	}

	if expiredStr := c.Query("isExpired"); expiredStr != "" {
		val := expiredStr == "true"
		filter.IsExpired = &val
	}

	if expiringStr := c.Query("isExpiring"); expiringStr != "" {
		val := expiringStr == "true"
		filter.IsExpiring = &val
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if limit < 1 {
		limit = 20
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	filter.Page = page
	filter.Limit = limit

	items, total, err := h.itemService.List(userID, filter)
	if err != nil {
		fail(c, "INTERNAL_ERROR", err)
		return
	}

	if items == nil {
		items = []models.Item{} // ensure non-nil in json
	}

	meta := &Meta{
		Page:  page,
		Limit: limit,
		Total: total,
	}

	SendSuccessWithMeta(c, http.StatusOK, items, meta, "")
}

func (h *ItemHandler) Create(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	var req service.CreateItemRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	item, err := h.itemService.Create(userID, req)
	if err != nil {
		fail(c, "CREATE_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusCreated, item, "Item created successfully")
}

func (h *ItemHandler) GetByID(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid item ID format", nil)
		return
	}

	detail, err := h.itemService.GetByID(userID, id)
	if err != nil {
		fail(c, "ITEM_NOT_FOUND", err)
		return
	}

	SendSuccess(c, http.StatusOK, detail, "")
}

func (h *ItemHandler) Update(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid item ID format", nil)
		return
	}

	var req service.UpdateItemRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	item, err := h.itemService.Update(userID, id, req)
	if err != nil {
		fail(c, "UPDATE_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusOK, item, "Item updated successfully")
}

func (h *ItemHandler) Move(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid item ID format", nil)
		return
	}

	var req MoveItemRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	err = h.itemService.Move(userID, id, req.TargetBoxID)
	if err != nil {
		fail(c, "MOVE_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusOK, gin.H{"id": id, "targetBoxId": req.TargetBoxID}, "Item moved successfully")
}

func (h *ItemHandler) UpdateQuantity(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid item ID format", nil)
		return
	}

	var req UpdateQuantityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error(), nil)
		return
	}

	if (req.Quantity == nil) == (req.Delta == nil) {
		SendError(c, http.StatusBadRequest, "INVALID_INPUT", "provide exactly one of quantity or delta", nil)
		return
	}

	if req.Delta != nil {
		qty, err := h.itemService.AdjustQuantity(userID, id, *req.Delta, req.Reason, req.Note, req.IdempotencyKey)
		if err != nil {
			fail(c, "UPDATE_QUANTITY_FAILED", err)
			return
		}
		SendSuccess(c, http.StatusOK, gin.H{"id": id, "quantity": qty}, "Quantity updated successfully")
		return
	}

	err = h.itemService.UpdateQuantity(userID, id, *req.Quantity, req.Reason, req.Note)
	if err != nil {
		fail(c, "UPDATE_QUANTITY_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusOK, gin.H{"id": id, "quantity": service.RoundQuantity(*req.Quantity)}, "Quantity updated successfully")
}

func (h *ItemHandler) Delete(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid item ID format", nil)
		return
	}

	err = h.itemService.Delete(userID, id)
	if err != nil {
		fail(c, "DELETE_FAILED", err)
		return
	}

	SendSuccess(c, http.StatusOK, gin.H{"deleted": id}, "Item deleted successfully")
}

func (h *ItemHandler) Movements(c *gin.Context) {
	userID, ok := middleware.GetCurrentUserID(c)
	if !ok {
		SendError(c, http.StatusUnauthorized, "UNAUTHORIZED", "User not authenticated", nil)
		return
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		SendError(c, http.StatusBadRequest, "INVALID_ID", "Invalid item ID format", nil)
		return
	}
	res, err := h.itemService.Movements(userID, id)
	if err != nil {
		fail(c, "GET_MOVEMENTS_FAILED", err)
		return
	}
	SendSuccess(c, http.StatusOK, res, "Movements retrieved successfully")
}
