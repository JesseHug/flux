package repo

import (
	"errors"
	"strconv"
	"strings"

	"go-backend/internal/store/model"

	"gorm.io/gorm"
)

func (r *Repository) ListNodeGroups() ([]model.NodeGroup, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var out []model.NodeGroup
	err := r.db.Order("inx ASC, id ASC").Find(&out).Error
	return out, err
}

func (r *Repository) GetNodeGroup(id int64) (*model.NodeGroup, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var g model.NodeGroup
	res := r.db.Where("id = ?", id).Limit(1).Find(&g)
	if res.Error != nil || res.RowsAffected == 0 {
		return nil, res.Error
	}
	return &g, nil
}

func (r *Repository) SaveNodeGroup(g *model.NodeGroup) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Save(g).Error
}

func (r *Repository) DeleteNodeGroup(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Where("id = ?", id).Delete(&model.NodeGroup{}).Error
}

// UpdateNodeGroupOrder sets the groups' display order.
func (r *Repository) UpdateNodeGroupOrder(ids []int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		for i, id := range ids {
			if err := tx.Model(&model.NodeGroup{}).Where("id = ?", id).Update("inx", i).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ParseGroupIDs reads a comma separated id list.
func ParseGroupIDs(s string) []int64 {
	var out []int64
	for _, part := range strings.Split(s, ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
			out = append(out, id)
		}
	}
	return out
}

// FormatGroupIDs writes an id list as stored.
func FormatGroupIDs(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}
