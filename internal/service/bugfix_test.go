package service_test

import (
	"errors"
	"strings"
	"testing"

	"inventory_backend/internal/config"
	"inventory_backend/internal/models"
	"inventory_backend/internal/service"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type brokenUserRepo struct {
	*mockUserRepo
	err error
}

func (r brokenUserRepo) GetByEmail(string) (*models.User, error) { return nil, r.err }

func testConfig(env string) *config.Config {
	return &config.Config{AppEnv: env, JWTSecret: "s", JWTExpirationHours: 1}
}

func TestAuthService_SecondGoogleLoginKeepsSessions(t *testing.T) {
	users := newMockUserRepo()
	svc := service.NewAuthService(users, newMockSettingsRepo(), testConfig("test"))
	tok := "mock_token"
	for i := 0; i < 3; i++ {
		if _, err := svc.LoginWithGoogle("g@example.com", "G", nil, &tok); err != nil {
			t.Fatal(err)
		}
	}
	if v := users.users["g@example.com"].TokenVersion; v != 0 {
		t.Errorf("token version = %d, want 0", v)
	}
	// Linking a password account revokes once, not on the logins after it.
	if _, err := svc.Register("L", "l@example.com", "password123"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := svc.LoginWithGoogle("l@example.com", "L", nil, &tok); err != nil {
			t.Fatal(err)
		}
	}
	if v := users.users["l@example.com"].TokenVersion; v != 1 {
		t.Errorf("token version after linking = %d, want 1", v)
	}
}

func TestAuthService_ErrorKinds(t *testing.T) {
	svc := service.NewAuthService(newMockUserRepo(), newMockSettingsRepo(), testConfig("production"))
	// 25 three-byte runes are 75 bytes.
	if _, err := svc.Register("U", "u@example.com", strings.Repeat("ệ", 25)); !isInvalid(err) {
		t.Errorf("over-long password: %v", err)
	}
	if _, err := svc.Register("U", "u@example.com", strings.Repeat("a", 72)); err != nil {
		t.Errorf("72 bytes must be accepted: %v", err)
	}
	mock := "mock_token"
	if _, err := svc.LoginWithGoogle("u@example.com", "U", nil, &mock); !isInvalid(err) {
		t.Errorf("mock token outside test: %v", err)
	}

	down := errors.New("connection refused")
	broken := service.NewAuthService(brokenUserRepo{newMockUserRepo(), down}, newMockSettingsRepo(), testConfig("test"))
	if _, err := broken.Login("u@example.com", "password123"); !errors.Is(err, down) {
		t.Errorf("database error must pass through, got %v", err)
	}
	missing := service.NewAuthService(brokenUserRepo{newMockUserRepo(), gorm.ErrRecordNotFound}, newMockSettingsRepo(), testConfig("test"))
	if _, err := missing.Login("u@example.com", "password123"); !isInvalid(err) {
		t.Errorf("unknown account: %v", err)
	}
}

func TestItemService_InputRules(t *testing.T) {
	svc, user, boxID := setupItemSvc(t)
	str := func(s string) *string { return &s }
	num := func(f float64) *float64 { return &f }
	req := func() service.CreateItemRequest {
		return service.CreateItemRequest{Name: " Drill ", BoxID: boxID, CategoryID: "Tools", Unit: str("pcs"),
			SerialNumber: str("  "), Barcode: str(" 123 "), PurchasePrice: num(5)}
	}

	blank := req()
	blank.Name = "   "
	if _, err := svc.Create(user, blank); !isInvalid(err) {
		t.Errorf("blank name: %v", err)
	}
	negative := req()
	negative.PurchasePrice = num(-1)
	if _, err := svc.Create(user, negative); !isInvalid(err) {
		t.Errorf("negative price on create: %v", err)
	}

	item, err := svc.Create(user, req())
	if err != nil {
		t.Fatal(err)
	}
	if item.Name != "Drill" || item.SerialNumber != nil || item.Barcode == nil || *item.Barcode != "123" {
		t.Errorf("not normalised: %q %v %v", item.Name, item.SerialNumber, item.Barcode)
	}

	for name, r := range map[string]service.UpdateItemRequest{
		"empty name":     {Name: str("")},
		"negative price": {PurchasePrice: num(-0.01)},
	} {
		if _, err := svc.Update(user, item.ID, r); !isInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := svc.Update(user, item.ID, service.UpdateItemRequest{Unit: str("  "), Barcode: str(""), ClearPurchasePrice: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Unit != "pcs" || got.Barcode != nil || got.PurchasePrice != nil {
		t.Errorf("update: unit=%q barcode=%v price=%v", got.Unit, got.Barcode, got.PurchasePrice)
	}

	if _, err := svc.AdjustQuantity(user, item.ID, 0.001, "", "", ""); !isInvalid(err) {
		t.Errorf("delta rounding to zero: %v", err)
	}
	if q, err := svc.AdjustQuantity(user, item.ID, 1.006, "", "", ""); err != nil || q != 2.01 {
		t.Errorf("rounded delta: q=%v err=%v", q, err)
	}
}

func TestBoxService_TreeOrderOrphansAndBlankNames(t *testing.T) {
	repo := newMockBoxRepo()
	svc := service.NewBoxService(repo, nil)
	user := uuid.New()

	for name, r := range map[string]service.CreateBoxRequest{
		"name":  {Name: " ", Type: "box", Label: "l"},
		"label": {Name: "n", Type: "box", Label: "\t"},
	} {
		if _, err := svc.Create(user, r); !isInvalid(err) {
			t.Errorf("blank %s: %v", name, err)
		}
	}
	box, err := svc.Create(user, service.CreateBoxRequest{Name: "n", Type: "box", Label: "l"})
	if err != nil {
		t.Fatal(err)
	}
	empty := ""
	for _, r := range []service.UpdateBoxRequest{{Name: &empty}, {Label: &empty}} {
		if _, err := svc.Update(user, box.ID, r); !isInvalid(err) {
			t.Errorf("blank update: %v", err)
		}
	}
	gone := uuid.New()
	orphan := &models.Box{ID: uuid.New(), UserID: user, ParentID: &gone, Name: "orphan"}
	ordered := orderedBoxRepo{mockBoxRepo: newMockBoxRepo()}
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		ordered.all = append(ordered.all, models.Box{ID: uuid.New(), UserID: user, Name: n})
	}
	ordered.all = append(ordered.all, *orphan)
	res, err := service.NewBoxService(ordered, nil).List(user, "", true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range res.([]*models.Box) {
		names = append(names, b.Name)
	}
	if got := strings.Join(names, ","); got != "a,b,c,d,e,orphan" {
		t.Errorf("roots = %s", got)
	}
}

// orderedBoxRepo returns ListAll in a fixed order, like the SQL ORDER BY.
type orderedBoxRepo struct {
	*mockBoxRepo
	all []models.Box
}

func (r orderedBoxRepo) ListAll(uuid.UUID) ([]models.Box, error) {
	return append([]models.Box(nil), r.all...), nil
}
