package repository

import (
	"errors"
	"time"

	"inventory_backend/internal/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrItemNotFound      = errors.New("item not found")
	ErrItemAlreadyLent   = errors.New("item is already currently lent out")
	ErrItemNotLendable   = errors.New("cannot lend an item with status broken, disposed or lost")
	ErrQuantityExceeds   = errors.New("quantity exceeds the available stock of the item")
	ErrNothingToLend     = errors.New("nothing to lend: the item's quantity is 0")
	ErrLoanNotFound      = errors.New("lending record not found")
	ErrLoanAlreadyClosed = errors.New("item has already been returned")
)

type LendingRepository interface {
	Create(record *models.LendingRecord) error
	GetByID(id uuid.UUID, userID uuid.UUID) (*models.LendingRecord, error)
	GetActiveLoanByItemID(userID, itemID uuid.UUID) (*models.LendingRecord, error)
	Update(record *models.LendingRecord) error
	// LendItem atomically checks the item (row-locked), creates the record and marks the item lent.
	LendItem(userID uuid.UUID, record *models.LendingRecord) (*models.Item, error)
	// ReturnLoan atomically closes the record (row-locked) and sets the item back to stored.
	ReturnLoan(userID uuid.UUID, recordID uuid.UUID) error
	ListActive(userID uuid.UUID) ([]models.LendingRecord, error)
	// ListOverdue returns open loans whose expected return day is before today (YYYY-MM-DD, the user's local date).
	ListOverdue(userID uuid.UUID, today string) ([]models.LendingRecord, error)
	ListHistoryByItemID(userID uuid.UUID, itemID uuid.UUID) ([]models.LendingRecord, error)
	// ListReturned returns closed loans, newest return first, plus the total count.
	ListReturned(userID uuid.UUID, page, limit int) ([]models.LendingRecord, int64, error)
	CountActive(userID uuid.UUID) (int64, error)
	CountOverdue(userID uuid.UUID, today string) (int64, error)
}

type lendingRepo struct {
	db *gorm.DB
}

func NewLendingRepository(db *gorm.DB) LendingRepository {
	return &lendingRepo{db: db}
}

func (r *lendingRepo) Create(record *models.LendingRecord) error {
	return r.db.Create(record).Error
}

func (r *lendingRepo) GetByID(id uuid.UUID, userID uuid.UUID) (*models.LendingRecord, error) {
	var record models.LendingRecord
	err := r.db.Where("id = ? AND user_id = ?", id, userID).First(&record).Error
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (r *lendingRepo) GetActiveLoanByItemID(userID, itemID uuid.UUID) (*models.LendingRecord, error) {
	var record models.LendingRecord
	err := r.db.Where("item_id = ? AND actual_return_date IS NULL", itemID).Order("lent_date DESC").First(&record).Error
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (r *lendingRepo) Update(record *models.LendingRecord) error {
	return r.db.Save(record).Error
}

func (r *lendingRepo) LendItem(userID uuid.UUID, record *models.LendingRecord) (*models.Item, error) {
	var item models.Item
	err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", record.ItemID, userID).
			First(&item).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrItemNotFound
			}
			return err
		}

		switch item.Status {
		case "lent":
			return ErrItemAlreadyLent
		case "broken", "disposed", "lost":
			return ErrItemNotLendable
		}

		if item.Quantity <= 0 {
			return ErrNothingToLend
		}

		partial := record.Quantity > 0 && record.Quantity < item.Quantity
		if record.Quantity > item.Quantity {
			return ErrQuantityExceeds
		}

		record.PreviousStatus = item.Status
		if partial {
			// Lend part of the stock: the units leave on-hand quantity until returned.
			record.IsPartial = true
			if err := tx.Create(record).Error; err != nil {
				return err
			}
			item.Quantity -= record.Quantity
			if err := tx.Model(&models.Item{}).Where("id = ? AND user_id = ?", item.ID, userID).
				Updates(map[string]interface{}{"quantity": item.Quantity, "updated_at": time.Now().UTC()}).Error; err != nil {
				return err
			}
			return tx.Create(&models.StockMovement{UserID: userID, ItemID: item.ID, Delta: -record.Quantity,
				QuantityAfter: item.Quantity, Reason: models.MovementLend, Note: record.BorrowerName}).Error
		}

		record.Quantity = item.Quantity
		if err := tx.Create(record).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.Item{}).
			Where("id = ? AND user_id = ?", item.ID, userID).
			Update("status", "lent").Error; err != nil {
			return err
		}
		item.Status = "lent"
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *lendingRepo) ReturnLoan(userID uuid.UUID, recordID uuid.UUID) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		var record models.LendingRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", recordID, userID).
			First(&record).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrLoanNotFound
			}
			return err
		}
		if record.ActualReturnDate != nil {
			return ErrLoanAlreadyClosed
		}

		now := time.Now().UTC()
		if err := tx.Model(&models.LendingRecord{}).
			Where("id = ? AND user_id = ?", record.ID, userID).
			Update("actual_return_date", now).Error; err != nil {
			return err
		}
		if record.IsPartial {
			// Put the lent units back on the shelf; the item status never changed.
			var item models.Item
			if err := tx.Unscoped().Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND user_id = ?", record.ItemID, userID).First(&item).Error; err != nil {
				return err
			}
			item.Quantity += record.Quantity
			if err := tx.Unscoped().Model(&models.Item{}).Where("id = ? AND user_id = ?", item.ID, userID).
				Updates(map[string]interface{}{"quantity": item.Quantity, "updated_at": now}).Error; err != nil {
				return err
			}
			return tx.Create(&models.StockMovement{UserID: userID, ItemID: item.ID, Delta: record.Quantity,
				QuantityAfter: item.Quantity, Reason: models.MovementReturn, Note: record.BorrowerName}).Error
		}
		restored := record.PreviousStatus
		if restored == "" || restored == "lent" {
			restored = "stored"
		}
		return tx.Unscoped().Model(&models.Item{}).
			Where("id = ? AND user_id = ?", record.ItemID, userID).
			Update("status", restored).Error
	})
}

func (r *lendingRepo) ListActive(userID uuid.UUID) ([]models.LendingRecord, error) {
	var records []models.LendingRecord
	err := r.db.Where("user_id = ? AND actual_return_date IS NULL", userID).
		Order("lent_date DESC").
		Find(&records).Error
	if err != nil {
		return nil, err
	}
	if err := r.populateItemInfo(userID, records); err != nil {
		return nil, err
	}
	return records, nil
}

// overdueCond compares calendar days: a loan due today is not overdue until tomorrow.
const overdueCond = "user_id = ? AND actual_return_date IS NULL AND expected_return_date IS NOT NULL AND (expected_return_date AT TIME ZONE 'UTC')::date < ?::date"

func (r *lendingRepo) ListOverdue(userID uuid.UUID, today string) ([]models.LendingRecord, error) {
	var records []models.LendingRecord
	err := r.db.Where(overdueCond, userID, today).
		Order("expected_return_date ASC").
		Find(&records).Error
	if err != nil {
		return nil, err
	}
	if err := r.populateItemInfo(userID, records); err != nil {
		return nil, err
	}
	return records, nil
}

func (r *lendingRepo) ListHistoryByItemID(userID uuid.UUID, itemID uuid.UUID) ([]models.LendingRecord, error) {
	var records []models.LendingRecord
	err := r.db.Where("user_id = ? AND item_id = ?", userID, itemID).
		Order("lent_date DESC").
		Find(&records).Error
	if err != nil {
		return nil, err
	}
	if err := r.populateItemInfo(userID, records); err != nil {
		return nil, err
	}
	return records, nil
}

func (r *lendingRepo) ListReturned(userID uuid.UUID, page, limit int) ([]models.LendingRecord, int64, error) {
	q := r.db.Model(&models.LendingRecord{}).Where("user_id = ? AND actual_return_date IS NOT NULL", userID)
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	records := []models.LendingRecord{}
	err := q.Order("actual_return_date DESC, id").Limit(limit).Offset((page - 1) * limit).Find(&records).Error
	if err != nil {
		return nil, 0, err
	}
	if err := r.populateItemInfo(userID, records); err != nil {
		return nil, 0, err
	}
	return records, total, nil
}

func (r *lendingRepo) CountActive(userID uuid.UUID) (int64, error) {
	var count int64
	err := r.db.Model(&models.LendingRecord{}).
		Where("user_id = ? AND actual_return_date IS NULL", userID).
		Count(&count).Error
	return count, err
}

func (r *lendingRepo) CountOverdue(userID uuid.UUID, today string) (int64, error) {
	var count int64
	err := r.db.Model(&models.LendingRecord{}).
		Where(overdueCond, userID, today).
		Count(&count).Error
	return count, err
}

func (r *lendingRepo) populateItemInfo(userID uuid.UUID, records []models.LendingRecord) error {
	if len(records) == 0 {
		return nil
	}
	var itemIDs []uuid.UUID
	for _, rec := range records {
		itemIDs = append(itemIDs, rec.ItemID)
	}
	var items []models.Item
	if err := r.db.Unscoped().Where("user_id = ? AND id IN ?", userID, itemIDs).Select("id, name, barcode").Find(&items).Error; err != nil {
		return err
	}
	itemMap := make(map[uuid.UUID]models.Item)
	for _, it := range items {
		itemMap[it.ID] = it
	}
	for i := range records {
		if it, exists := itemMap[records[i].ItemID]; exists {
			records[i].ItemName = it.Name
			if it.Barcode != nil {
				records[i].ItemCode = *it.Barcode
			}
		}
	}
	return nil
}
