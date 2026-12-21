package op

import (
	"fmt"
	"sort"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// importProxySubscriptions 按订阅名称自然键增量导入 Clash 订阅，返回旧 ID -> 新 ID 映射。
func importProxySubscriptions(tx *gorm.DB, rows []model.ProxySubscription) (map[uint]uint, int64, error) {
	idMap := make(map[uint]uint, len(rows))
	if len(rows) == 0 {
		return idMap, 0, nil
	}
	var existing []model.ProxySubscription
	if err := tx.Select("id", "name").Find(&existing).Error; err != nil {
		return nil, 0, fmt.Errorf("import proxy_subscriptions: %w", err)
	}
	nameToID := make(map[string]uint, len(existing)+len(rows))
	occupied := make(map[uint]struct{}, len(existing)+len(rows))
	for _, s := range existing {
		nameToID[s.Name] = s.ID
		occupied[s.ID] = struct{}{}
	}

	sorted := append([]model.ProxySubscription(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	var inserted int64
	for _, row := range sorted {
		oldID := row.ID
		if existingID, ok := nameToID[row.Name]; ok {
			idMap[oldID] = existingID
			continue
		}
		if row.ID != 0 {
			if _, conflict := occupied[row.ID]; conflict {
				row.ID = 0
			}
		}
		if err := tx.Create(&row).Error; err != nil {
			return nil, 0, fmt.Errorf("import proxy_subscription %q: %w", row.Name, err)
		}
		occupied[row.ID] = struct{}{}
		nameToID[row.Name] = row.ID
		idMap[oldID] = row.ID
		inserted++
	}
	return idMap, inserted, nil
}

// importProxyNodes 按 node_key 自然键增量导入订阅节点，重映射所属订阅 ID。
func importProxyNodes(tx *gorm.DB, rows []model.ProxyNode, subIDMap map[uint]uint) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	var inserted int64
	for _, row := range rows {
		newSubID, ok := subIDMap[row.SubscriptionID]
		if !ok {
			continue
		}
		row.ID = 0
		row.SubscriptionID = newSubID
		res := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "node_key"}},
			DoNothing: true,
		}).Create(&row)
		if res.Error != nil {
			return 0, fmt.Errorf("import proxy_node %q: %w", row.NodeKey, res.Error)
		}
		inserted += res.RowsAffected
	}
	return inserted, nil
}
