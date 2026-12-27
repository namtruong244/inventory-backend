package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"inventory_backend/internal/config"
	"inventory_backend/internal/handler"
	"inventory_backend/internal/middleware"
	"inventory_backend/internal/repository"
	"inventory_backend/internal/service"
	"inventory_backend/internal/storage"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// SetupRouter initializes repositories, services, handlers, and the Gin engine.
// TrashRetentionDays is how long soft-deleted data stays restorable before the
// scheduled purge removes it for good.
const TrashRetentionDays = 30

// NewTrashPurger builds the job run by the scheduled (EventBridge) Lambda event.
func NewTrashPurger(cfg *config.Config, db *gorm.DB) (func() (int64, error), error) {
	storageProvider, err := storage.NewStorageProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize storage provider: %w", err)
	}
	svc := service.NewTrashService(repository.NewTrashRepository(db), service.WithTrashFileStorage(storageProvider))
	return func() (int64, error) { return svc.PurgeExpired(TrashRetentionDays) }, nil
}

func SetupRouter(cfg *config.Config, db *gorm.DB) (*gin.Engine, error) {
	// Set Gin mode
	if cfg.AppEnv == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	// 1. Storage Provider
	storageProvider, err := storage.NewStorageProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize storage provider: %w", err)
	}

	// 2. Initialize Repositories
	userRepo := repository.NewUserRepository(db)
	settingsRepo := repository.NewSettingsRepository(db)
	categoryRepo := repository.NewCategoryRepository(db)
	boxRepo := repository.NewBoxRepository(db)
	itemRepo := repository.NewItemRepository(db)
	lendingRepo := repository.NewLendingRepository(db)

	// 3. Initialize Services
	authService := service.NewAuthService(userRepo, settingsRepo, cfg, service.WithFileStorage(storageProvider))
	settingsService := service.NewSettingsService(settingsRepo, userRepo)
	categoryService := service.NewCategoryService(categoryRepo)
	boxService := service.NewBoxService(boxRepo, itemRepo)
	itemService := service.NewItemService(itemRepo, boxRepo, lendingRepo, settingsRepo, categoryRepo, repository.NewMovementRepository(db))
	lendingService := service.NewLendingService(lendingRepo, itemRepo, settingsRepo)
	scanService := service.NewScanService(boxRepo, itemRepo)
	alertService := service.NewAlertService(db, settingsRepo, lendingRepo)
	reportService := service.NewReportService(db, itemRepo, boxRepo, settingsRepo)
	mediaService := service.NewMediaService(storageProvider)

	// 4. Initialize Handlers
	authHandler := handler.NewAuthHandler(authService)
	settingsHandler := handler.NewSettingsHandler(settingsService)
	categoryHandler := handler.NewCategoryHandler(categoryService)
	boxHandler := handler.NewBoxHandler(boxService)
	itemHandler := handler.NewItemHandler(itemService)
	lendingHandler := handler.NewLendingHandler(lendingService)
	trashService := service.NewTrashService(repository.NewTrashRepository(db), service.WithTrashFileStorage(storageProvider))
	trashHandler := handler.NewTrashHandler(trashService)
	scanHandler := handler.NewScanHandler(scanService)
	alertHandler := handler.NewAlertHandler(alertService)
	reportHandler := handler.NewReportHandler(reportService)
	mediaHandler := handler.NewMediaHandler(mediaService)

	// 5. Setup Gin Router
	router := gin.New()
	// Without this gin believes every X-Forwarded-For header, so a client could send a
	// different fake address on each request and never hit the login rate limit.
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return nil, fmt.Errorf("invalid TRUSTED_PROXIES: %w", err)
	}
	// Route on the escaped path so a "/" sent as %2F stays inside one parameter
	// (category names). Values are left escaped here: gin would also turn "+" into a
	// space, so the handler that needs it unescapes with url.PathUnescape.
	router.UseRawPath = true
	router.UnescapePathValues = false
	router.Use(gin.Recovery())
	router.Use(gin.Logger())
	router.Use(middleware.CORSMiddleware(cfg.CORSAllowedOrigins, cfg.AppEnv == "production"))

	// Static file serving only if using local storage
	if strings.ToLower(cfg.StorageDriver) == "local" || cfg.StorageDriver == "" {
		// Files are unguessable (UUID names) rather than authenticated, so the
		// headers stop browsers from sniffing or executing them as pages.
		uploads := router.Group("/uploads", func(c *gin.Context) {
			c.Header("X-Content-Type-Options", "nosniff")
			c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
		})
		uploads.Static("/", cfg.UploadDir)
	}

	// Health check endpoint
	router.GET("/health", func(c *gin.Context) {
		storageType := cfg.StorageDriver
		if storageType == "" {
			storageType = "local"
		}
		handler.SendSuccess(c, http.StatusOK, gin.H{
			"status":    "healthy",
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"version":   "1.0.0",
			"storage":   storageType,
			"env":       cfg.AppEnv,
		}, "Inventory Backend API is running")
	})

	// API v1 Group
	v1 := router.Group("/api/v1")
	{
		// Public Authentication Routes
		authGroup := v1.Group("/auth")
		// 30 (AUTH_RATE_LIMIT) login/register attempts per IP per 15 minutes.
		authRateLimit := cfg.AuthRateLimit
		if authRateLimit < 1 {
			authRateLimit = 30
		}
		authGroup.Use(middleware.NewRateLimiter(authRateLimit, 15*time.Minute).Middleware())
		{
			authGroup.POST("/register", authHandler.Register)
			authGroup.POST("/login", authHandler.Login)
			authGroup.POST("/google", authHandler.GoogleLogin)
		}

		// Protected Routes
		protected := v1.Group("")
		protected.Use(middleware.AuthMiddleware(cfg.JWTSecret, func(id uuid.UUID, tv int) (bool, error) {
			u, err := userRepo.GetByID(id)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			return u != nil && u.TokenVersion == tv, nil
		}))
		{
			// Auth Profile
			protected.GET("/auth/me", authHandler.Me)
			protected.DELETE("/auth/me", authHandler.DeleteMe)
			protected.POST("/auth/refresh", authHandler.Refresh)
			protected.POST("/auth/logout-all", authHandler.LogoutAll)

			// Settings & Profile
			protected.GET("/settings", settingsHandler.GetSettings)
			protected.PATCH("/settings", settingsHandler.UpdateSettings)
			protected.PATCH("/user/profile", settingsHandler.UpdateProfile)

			// Categories
			categoriesGroup := protected.Group("/categories")
			{
				categoriesGroup.GET("", categoryHandler.List)
				categoriesGroup.POST("", categoryHandler.Create)
				categoriesGroup.DELETE("/:name", categoryHandler.Delete)
			}

			// Boxes / Storage Spaces
			boxesGroup := protected.Group("/boxes")
			{
				boxesGroup.GET("", boxHandler.List)
				boxesGroup.POST("", boxHandler.Create)
				boxesGroup.GET("/:id", boxHandler.GetByID)
				boxesGroup.PUT("/:id", boxHandler.Update)
				boxesGroup.PATCH("/:id/move", boxHandler.Move)
				boxesGroup.DELETE("/:id", boxHandler.Delete)
			}

			// Items / Asset Catalog
			itemsGroup := protected.Group("/items")
			{
				itemsGroup.GET("", itemHandler.List)
				itemsGroup.POST("", itemHandler.Create)
				itemsGroup.GET("/:id", itemHandler.GetByID)
				itemsGroup.PUT("/:id", itemHandler.Update)
				itemsGroup.PATCH("/:id/move", itemHandler.Move)
				itemsGroup.PATCH("/:id/quantity", itemHandler.UpdateQuantity)
				itemsGroup.GET("/:id/movements", itemHandler.Movements)
				itemsGroup.DELETE("/:id", itemHandler.Delete)
			}

			trashGroup := protected.Group("/trash")
			{
				trashGroup.GET("", trashHandler.List)
				trashGroup.DELETE("", trashHandler.Empty)
				trashGroup.POST("/items/:id/restore", trashHandler.RestoreItem)
				trashGroup.POST("/boxes/:id/restore", trashHandler.RestoreBox)
				trashGroup.DELETE("/items/:id", trashHandler.PurgeItem)
				trashGroup.DELETE("/boxes/:id", trashHandler.PurgeBox)
			}

			// Lending & Borrowing Tracker
			lendingGroup := protected.Group("/lending")
			{
				lendingGroup.POST("/lend", lendingHandler.Lend)
				lendingGroup.POST("/:id/return", lendingHandler.Return)
				lendingGroup.GET("/active", lendingHandler.Active)
				lendingGroup.GET("/overdue", lendingHandler.Overdue)
				lendingGroup.GET("/history", lendingHandler.History)
			}

			// Barcode & QR Code Scanning
			scanGroup := protected.Group("/scan")
			{
				scanGroup.GET("/lookup", scanHandler.Lookup)
			}

			// Alerts & Dashboard
			alertsGroup := protected.Group("/alerts")
			{
				alertsGroup.GET("/summary", alertHandler.Summary)
				alertsGroup.GET("/all", alertHandler.All)
			}

			// Reports & Inventory Audit
			reportsGroup := protected.Group("/reports")
			{
				reportsGroup.GET("/inventory-health", reportHandler.InventoryHealth)
				reportsGroup.GET("/export", reportHandler.Export)
			}

			// Media Upload
			mediaGroup := protected.Group("/media")
			// 60 uploads per user per 10 minutes: files are up to 10 MB each.
			mediaGroup.Use(middleware.NewRateLimiter(60, 10*time.Minute).PerUser())
			{
				mediaGroup.POST("/upload", mediaHandler.Upload)
			}
		}
	}

	return router, nil
}
