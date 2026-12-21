package op

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/conf"
	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/proxyengine"
	"github.com/bestruirui/octopus/internal/rhttp"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	MaxProxyBatchTestTargets = 15 // 单次批量出口实测上限，避免反代超时。
)

var (
	proxyPoolMu   sync.Mutex
	proxyManager  *proxyengine.Manager
	proxyPoolOnce sync.Once

	proxyNodeCacheMu sync.RWMutex
	proxyNodeCache   = make(map[string]model.ProxyNode)
)

// ProxySubscriptionView 是返回给前端的脱敏订阅视图（绝不返回含 token 的明文 URL）。
type ProxySubscriptionView struct {
	ID                    uint       `json:"id"`
	Name                  string     `json:"name"`
	MaskedURL             string     `json:"masked_url"`
	Enabled               bool       `json:"enabled"`
	FetchViaProxy         bool       `json:"fetch_via_proxy"`
	UserAgent             string     `json:"user_agent"`
	UpdateIntervalMinutes int        `json:"update_interval_minutes"`
	NodeCount             int        `json:"node_count"`
	SkippedCount          int        `json:"skipped_count"`
	UploadBytes           int64      `json:"upload_bytes"`
	DownloadBytes         int64      `json:"download_bytes"`
	TotalBytes            int64      `json:"total_bytes"`
	ExpireAt              int64      `json:"expire_at"`
	LastSyncedAt          *time.Time `json:"last_synced_at,omitempty"`
	LastError             string     `json:"last_error,omitempty"`
	ReferencedChannels    int        `json:"referenced_channels"`
	ReferencedKeys        int        `json:"referenced_keys"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// ProxySubscriptionInput 用于新建或更新订阅。更新时 URL 留空表示保留原 URL。
type ProxySubscriptionInput struct {
	Name                  string `json:"name"`
	URL                   string `json:"url"`
	Enabled               *bool  `json:"enabled"`
	FetchViaProxy         *bool  `json:"fetch_via_proxy"`
	UserAgent             string `json:"user_agent"`
	UpdateIntervalMinutes *int   `json:"update_interval_minutes"`
	RefreshNow            bool   `json:"refresh_now"`
}

// ProxyEngineConfigInput 是管理员更新引擎配置时的输入。
type ProxyEngineConfigInput struct {
	Enabled         *bool   `json:"enabled"`
	BinaryPath      *string `json:"binary_path"`
	ListenPort      *int    `json:"listen_port"`
	URLTestInterval *string `json:"urltest_interval"`
}

// ProxyNodesPayload 返回全部节点、自动容灾组及订阅名称映射，供管理页与渠道/Key 选择器共用。
type ProxyNodesPayload struct {
	Nodes  []ProxyNodeView          `json:"nodes"`
	Groups []proxyengine.ProxyGroup `json:"groups"`
}

// ProxyNodeView 是节点展示模型（不含 outbound_json 凭据）。
type ProxyNodeView struct {
	ID               uint       `json:"id"`
	SubscriptionID   uint       `json:"subscription_id"`
	SubscriptionName string     `json:"subscription_name"`
	NodeKey          string     `json:"node_key"`
	Target           string     `json:"target"` // node:<node_key>
	Name             string     `json:"name"`
	Protocol         string     `json:"protocol"`
	Server           string     `json:"server"`
	Port             int        `json:"port"`
	Region           string     `json:"region"`
	Status           string     `json:"status"`
	LastLatencyMS    int        `json:"last_latency_ms"`
	LastExitIP       string     `json:"last_exit_ip,omitempty"`
	LastCheckedAt    *time.Time `json:"last_checked_at,omitempty"`
}

// ProxyRefreshResult 描述单次订阅刷新结果。
type ProxyRefreshResult struct {
	Subscription ProxySubscriptionView `json:"subscription"`
	ParsedCount  int                   `json:"parsed_count"`
	SkippedCount int                   `json:"skipped_count"`
	ReloadAction string                `json:"reload_action"`
	Warning      string                `json:"warning,omitempty"`
}

func resolveProxyDataDir() string {
	if dbPath := strings.TrimSpace(conf.AppConfig.Database.Path); dbPath != "" && dbPath != ":memory:" {
		return filepath.Dir(dbPath)
	}
	return "./data"
}

func getProxyManager() *proxyengine.Manager {
	proxyPoolOnce.Do(func() {
		proxyManager = proxyengine.NewManager(resolveProxyDataDir(), func(port int) {
			rhttp.ResetLocalProxyPort(port)
		})
	})
	return proxyManager
}

// ProxyPoolInit 在服务启动阶段（DB 迁移与缓存就绪之后、HTTP 启动之前）初始化内部密钥并同步 sing-box 引擎。
func ProxyPoolInit(ctx context.Context) error {
	if _, err := ensureSingboxAuthPassword(ctx); err != nil {
		return err
	}
	if err := reloadProxyNodeCache(ctx); err != nil {
		log.Warnf("proxy node cache warmup failed: %v", err)
	}
	if _, err := ProxyEngineSync(ctx); err != nil {
		// 引擎启动失败（例如尚未安装 sing-box 二进制）记录告警，不阻断主中转服务启动。
		log.Warnf("proxy engine initial sync: %v", err)
	}
	return nil
}

// ProxyPoolStop 优雅停止 sing-box 子进程（由 shutdown 回调在 HTTP 排空后调用）。
func ProxyPoolStop() error {
	if proxyManager == nil {
		return nil
	}
	return proxyManager.Stop()
}

// ProxyEngineStatus 返回当前 sing-box 引擎状态与运行参数（不含内部密码）。
func ProxyEngineStatus() map[string]any {
	cfgBin, _ := SettingGetString(model.SettingKeySingboxBinaryPath)
	enabled, _ := SettingGetBool(model.SettingKeySingboxEnabled)
	port := getSingboxListenPort()
	interval := getSingboxURLTestInterval()

	status := getProxyManager().Status(cfgBin)
	status.Enabled = enabled
	if status.ListenPort == 0 {
		status.ListenPort = port
		status.ListenAddr = fmt.Sprintf("127.0.0.1:%d", port)
	}
	return map[string]any{
		"status":           status,
		"configured_path":  strings.TrimSpace(cfgBin),
		"urltest_interval": interval,
	}
}

// ProxyEngineUpdateConfig 更新引擎设置并触发校验与平滑重载/启停。
func ProxyEngineUpdateConfig(ctx context.Context, in ProxyEngineConfigInput) (*proxyengine.ApplyResult, error) {
	if in.BinaryPath != nil {
		trimmed := strings.TrimSpace(*in.BinaryPath)
		s := model.Setting{Key: model.SettingKeySingboxBinaryPath, Value: trimmed}
		if err := s.Validate(); err != nil {
			return nil, err
		}
		if err := setSettingUpsert(ctx, model.SettingKeySingboxBinaryPath, trimmed); err != nil {
			return nil, err
		}
	}
	if in.ListenPort != nil {
		val := strconv.Itoa(*in.ListenPort)
		s := model.Setting{Key: model.SettingKeySingboxListenPort, Value: val}
		if err := s.Validate(); err != nil {
			return nil, err
		}
		if err := setSettingUpsert(ctx, model.SettingKeySingboxListenPort, val); err != nil {
			return nil, err
		}
	}
	if in.URLTestInterval != nil {
		val := strings.TrimSpace(*in.URLTestInterval)
		s := model.Setting{Key: model.SettingKeySingboxURLTestInterval, Value: val}
		if err := s.Validate(); err != nil {
			return nil, err
		}
		if err := setSettingUpsert(ctx, model.SettingKeySingboxURLTestInterval, val); err != nil {
			return nil, err
		}
	}
	if in.Enabled != nil {
		val := "false"
		if *in.Enabled {
			val = "true"
		}
		if err := setSettingUpsert(ctx, model.SettingKeySingboxEnabled, val); err != nil {
			return nil, err
		}
	}
	return ProxyEngineSync(ctx)
}

// ProxyEngineRestart 手动平滑重启 sing-box 进程。
func ProxyEngineRestart(ctx context.Context) error {
	if err := reloadProxyNodeCache(ctx); err != nil {
		return err
	}
	mgr := getProxyManager()
	if err := mgr.Restart(ctx); err != nil {
		// 若尚未启动过（如处于待机或刚装好二进制），走一次完整 Sync。
		_, syncErr := ProxyEngineSync(ctx)
		if syncErr != nil {
			return syncErr
		}
		return nil
	}
	return nil
}

// ProxyEngineSync 读取启用订阅的活跃节点并驱动 sing-box 配置预检与平滑重载。
func ProxyEngineSync(ctx context.Context) (*proxyengine.ApplyResult, error) {
	proxyPoolMu.Lock()
	defer proxyPoolMu.Unlock()

	enabled, _ := SettingGetBool(model.SettingKeySingboxEnabled)
	cfgBin, _ := SettingGetString(model.SettingKeySingboxBinaryPath)
	port := getSingboxListenPort()
	interval := getSingboxURLTestInterval()
	password, err := ensureSingboxAuthPassword(ctx)
	if err != nil {
		return nil, err
	}

	nodes, subNames, err := loadEnabledActiveProxyNodes(ctx)
	if err != nil {
		return nil, err
	}

	mgr := getProxyManager()
	return mgr.ApplyConfig(ctx, enabled, cfgBin, proxyengine.ConfigOptions{
		ListenPort:      port,
		AuthPassword:    password,
		URLTestInterval: interval,
		Nodes:           nodes,
		SubNames:        subNames,
	})
}

// ProxySubscriptionList 列出全部订阅（URL 已脱敏），附带渠道/Key 引用统计。
func ProxySubscriptionList(ctx context.Context) ([]ProxySubscriptionView, error) {
	var subs []model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).Order("id ASC").Find(&subs).Error; err != nil {
		return nil, fmt.Errorf("list proxy subscriptions: %w", err)
	}
	refChannels, refKeys := countSubscriptionReferences(ctx)
	views := make([]ProxySubscriptionView, 0, len(subs))
	for _, sub := range subs {
		views = append(views, toProxySubscriptionView(sub, refChannels[sub.ID], refKeys[sub.ID]))
	}
	return views, nil
}

// ProxySubscriptionCreate 创建 Clash 订阅；可选立即拉取解析并同步引擎。
func ProxySubscriptionCreate(ctx context.Context, in ProxySubscriptionInput) (*ProxyRefreshResult, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errors.New("subscription name is required")
	}
	rawURL, err := validateSubscriptionURL(in.URL)
	if err != nil {
		return nil, err
	}

	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	fetchViaProxy := false
	if in.FetchViaProxy != nil {
		fetchViaProxy = *in.FetchViaProxy
	}
	interval := 360
	if in.UpdateIntervalMinutes != nil {
		if *in.UpdateIntervalMinutes < 0 || *in.UpdateIntervalMinutes > 43200 {
			return nil, errors.New("update_interval_minutes must be between 0 and 43200")
		}
		interval = *in.UpdateIntervalMinutes
	}

	sub := model.ProxySubscription{
		Name:                  name,
		URL:                   rawURL,
		Enabled:               enabled,
		FetchViaProxy:         fetchViaProxy,
		UserAgent:             strings.TrimSpace(in.UserAgent),
		UpdateIntervalMinutes: interval,
	}
	if err := db.GetDB().WithContext(ctx).Create(&sub).Error; err != nil {
		return nil, fmt.Errorf("create proxy subscription: %w", err)
	}

	if in.RefreshNow {
		return ProxySubscriptionRefresh(ctx, sub.ID)
	}
	return &ProxyRefreshResult{
		Subscription: toProxySubscriptionView(sub, 0, 0),
		ReloadAction: "unchanged",
	}, nil
}

// ProxySubscriptionUpdate 更新订阅配置；若 URL 留空则保留原数据库 URL，且拒绝包含脱敏占位符的值。
func ProxySubscriptionUpdate(ctx context.Context, id uint, in ProxySubscriptionInput) (*ProxySubscriptionView, error) {
	var sub model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).First(&sub, id).Error; err != nil {
		return nil, fmt.Errorf("subscription not found")
	}
	prevEnabled := sub.Enabled

	if name := strings.TrimSpace(in.Name); name != "" {
		sub.Name = name
	}
	if trimmedURL := strings.TrimSpace(in.URL); trimmedURL != "" {
		validated, err := validateSubscriptionURL(trimmedURL)
		if err != nil {
			return nil, err
		}
		sub.URL = validated
	}
	if in.Enabled != nil {
		sub.Enabled = *in.Enabled
	}
	if in.FetchViaProxy != nil {
		sub.FetchViaProxy = *in.FetchViaProxy
	}
	if in.UserAgent != "" {
		sub.UserAgent = strings.TrimSpace(in.UserAgent)
	}
	if in.UpdateIntervalMinutes != nil {
		if *in.UpdateIntervalMinutes < 0 || *in.UpdateIntervalMinutes > 43200 {
			return nil, errors.New("update_interval_minutes must be between 0 and 43200")
		}
		sub.UpdateIntervalMinutes = *in.UpdateIntervalMinutes
	}

	if err := db.GetDB().WithContext(ctx).Save(&sub).Error; err != nil {
		return nil, fmt.Errorf("update proxy subscription: %w", err)
	}

	if prevEnabled != sub.Enabled {
		_ = reloadProxyNodeCache(ctx)
		if _, syncErr := ProxyEngineSync(ctx); syncErr != nil {
			log.Warnf("sync proxy engine after subscription toggle: %v", syncErr)
		}
	}

	refChannels, refKeys := countSubscriptionReferences(ctx)
	view := toProxySubscriptionView(sub, refChannels[sub.ID], refKeys[sub.ID])
	return &view, nil
}

// ProxySubscriptionDelete 删除订阅及其关联节点，并重载 sing-box 引擎。
func ProxySubscriptionDelete(ctx context.Context, id uint) (int, int, error) {
	var sub model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).First(&sub, id).Error; err != nil {
		return 0, 0, fmt.Errorf("subscription not found")
	}
	refChannels, refKeys := countSubscriptionReferences(ctx)
	affectedChannels := refChannels[id]
	affectedKeys := refKeys[id]

	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("subscription_id = ?", id).Delete(&model.ProxyNode{}).Error; err != nil {
			return err
		}
		return tx.Delete(&model.ProxySubscription{}, id).Error
	}); err != nil {
		return 0, 0, fmt.Errorf("delete proxy subscription: %w", err)
	}

	_ = reloadProxyNodeCache(ctx)
	if _, syncErr := ProxyEngineSync(ctx); syncErr != nil {
		log.Warnf("sync proxy engine after subscription delete: %v", syncErr)
	}
	return affectedChannels, affectedKeys, nil
}

// ProxySubscriptionRefresh 拉取并解析 Clash 订阅，增量更新节点表并触发配置预检与平滑重载。
// 防误清保护：若本次拉取或解析得到 0 个有效节点而此前存在 active 节点，则保留原节点仅记录 last_error。
func ProxySubscriptionRefresh(ctx context.Context, id uint) (*ProxyRefreshResult, error) {
	var sub model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).First(&sub, id).Error; err != nil {
		return nil, fmt.Errorf("subscription not found")
	}

	var existingActiveCount int64
	_ = db.GetDB().WithContext(ctx).Model(&model.ProxyNode{}).
		Where("subscription_id = ? AND status = ?", sub.ID, model.ProxyNodeStatusActive).
		Count(&existingActiveCount)

	var fetchClient *http.Client
	var err error
	if sub.FetchViaProxy {
		fetchClient, err = rhttp.Proxy()
		if err != nil {
			recordSubscriptionError(ctx, &sub, fmt.Sprintf("system proxy unavailable: %v", err))
			return nil, fmt.Errorf("fetch subscription via system proxy: %w", err)
		}
	} else {
		fetchClient, err = rhttp.Direct()
		if err != nil {
			recordSubscriptionError(ctx, &sub, err.Error())
			return nil, err
		}
	}

	fetched, err := proxyengine.FetchSubscription(ctx, sub.URL, sub.UserAgent, fetchClient)
	if err != nil {
		safeErr := SanitizeProxyText(err.Error(), sub.URL)
		recordSubscriptionError(ctx, &sub, safeErr)
		return nil, errors.New(safeErr)
	}

	parsed, err := proxyengine.ParseClashSubscription(sub.ID, fetched.Body)
	if err != nil || len(parsed.Nodes) == 0 {
		msg := "no valid proxy nodes parsed from subscription"
		if err != nil {
			msg = SanitizeProxyText(err.Error(), sub.URL)
		}
		if existingActiveCount > 0 {
			msg += fmt.Sprintf(" (preserved %d existing active nodes)", existingActiveCount)
		}
		recordSubscriptionError(ctx, &sub, msg)
		return nil, errors.New(msg)
	}

	now := time.Now()
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		activeKeys := make([]string, 0, len(parsed.Nodes))
		for _, pn := range parsed.Nodes {
			activeKeys = append(activeKeys, pn.NodeKey)
			row := model.ProxyNode{
				SubscriptionID: sub.ID,
				NodeKey:        pn.NodeKey,
				Name:           pn.Name,
				Protocol:       pn.Protocol,
				Server:         pn.Server,
				Port:           pn.Port,
				Region:         pn.Region,
				OutboundJSON:   pn.OutboundJSON,
				Status:         model.ProxyNodeStatusActive,
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "node_key"}},
				DoUpdates: clause.AssignmentColumns([]string{
					"subscription_id", "name", "protocol", "server", "port", "region", "outbound_json", "status", "updated_at",
				}),
			}).Create(&row).Error; err != nil {
				return fmt.Errorf("upsert proxy node %s: %w", pn.NodeKey, err)
			}
		}

		// 不在本次订阅中的历史节点标记为 missing（保留绑定信息供前端告警与降级）。
		if err := tx.Model(&model.ProxyNode{}).
			Where("subscription_id = ? AND node_key NOT IN ?", sub.ID, activeKeys).
			Update("status", model.ProxyNodeStatusMissing).Error; err != nil {
			return fmt.Errorf("mark missing proxy nodes: %w", err)
		}

		sub.NodeCount = len(parsed.Nodes)
		sub.SkippedCount = parsed.SkippedCount
		if fetched.UserInfo.UploadBytes > 0 || fetched.UserInfo.DownloadBytes > 0 || fetched.UserInfo.TotalBytes > 0 || fetched.UserInfo.ExpireAt > 0 {
			sub.UploadBytes = fetched.UserInfo.UploadBytes
			sub.DownloadBytes = fetched.UserInfo.DownloadBytes
			sub.TotalBytes = fetched.UserInfo.TotalBytes
			sub.ExpireAt = fetched.UserInfo.ExpireAt
		}
		sub.LastSyncedAt = &now
		sub.LastError = ""
		return tx.Save(&sub).Error
	}); err != nil {
		return nil, err
	}

	_ = reloadProxyNodeCache(ctx)

	reloadAction := "unchanged"
	warning := ""
	if enabled, _ := SettingGetBool(model.SettingKeySingboxEnabled); enabled {
		applyRes, syncErr := ProxyEngineSync(ctx)
		if syncErr != nil {
			warning = SanitizeProxyText(syncErr.Error(), sub.URL)
		} else if applyRes != nil {
			reloadAction = applyRes.Action
		}
	}

	refChannels, refKeys := countSubscriptionReferences(ctx)
	return &ProxyRefreshResult{
		Subscription: toProxySubscriptionView(sub, refChannels[sub.ID], refKeys[sub.ID]),
		ParsedCount:  len(parsed.Nodes),
		SkippedCount: parsed.SkippedCount,
		ReloadAction: reloadAction,
		Warning:      warning,
	}, nil
}

// ProxySubscriptionAutoRefreshTask 由定时调度每 5 分钟检查一次需要自动更新的订阅。
func ProxySubscriptionAutoRefreshTask() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var subs []model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).
		Where("enabled = ? AND update_interval_minutes > 0", true).
		Find(&subs).Error; err != nil {
		return
	}
	now := time.Now()
	for _, sub := range subs {
		if sub.LastSyncedAt != nil && now.Sub(*sub.LastSyncedAt) < time.Duration(sub.UpdateIntervalMinutes)*time.Minute {
			continue
		}
		if _, err := ProxySubscriptionRefresh(ctx, sub.ID); err != nil {
			log.Warnf("auto refresh subscription %q failed: %v", sub.Name, err)
		}
	}
}

// ProxyNodesAndGroupsList 返回全部节点视图（不含 outbound_json）与自动派生的 urltest 容灾组。
func ProxyNodesAndGroupsList(ctx context.Context) (*ProxyNodesPayload, error) {
	var subs []model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).Find(&subs).Error; err != nil {
		return nil, fmt.Errorf("load proxy subscriptions: %w", err)
	}
	subNames := make(map[uint]string, len(subs))
	enabledSubs := make(map[uint]bool, len(subs))
	for _, s := range subs {
		subNames[s.ID] = s.Name
		enabledSubs[s.ID] = s.Enabled
	}

	var rows []model.ProxyNode
	if err := db.GetDB().WithContext(ctx).
		Select("id, subscription_id, node_key, name, protocol, server, port, region, status, last_latency_ms, last_exit_ip, last_checked_at").
		Order("subscription_id ASC, region ASC, name ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list proxy nodes: %w", err)
	}

	enabledActive := make([]model.ProxyNode, 0, len(rows))
	views := make([]ProxyNodeView, 0, len(rows))
	for _, row := range rows {
		effectiveStatus := row.Status
		if !enabledSubs[row.SubscriptionID] && effectiveStatus == model.ProxyNodeStatusActive {
			effectiveStatus = model.ProxyNodeStatusMissing
		}
		views = append(views, ProxyNodeView{
			ID:               row.ID,
			SubscriptionID:   row.SubscriptionID,
			SubscriptionName: subNames[row.SubscriptionID],
			NodeKey:          row.NodeKey,
			Target:           model.ProxyTargetPrefixNode + row.NodeKey,
			Name:             row.Name,
			Protocol:         row.Protocol,
			Server:           row.Server,
			Port:             row.Port,
			Region:           row.Region,
			Status:           effectiveStatus,
			LastLatencyMS:    row.LastLatencyMS,
			LastExitIP:       row.LastExitIP,
			LastCheckedAt:    row.LastCheckedAt,
		})
		if enabledSubs[row.SubscriptionID] && row.Status == model.ProxyNodeStatusActive {
			enabledActive = append(enabledActive, row)
		}
	}

	groups := proxyengine.DeriveURLTestGroups(enabledActive, subNames)
	return &ProxyNodesPayload{
		Nodes:  views,
		Groups: groups,
	}, nil
}

// ProxyTargetsTest 经由 sing-box 单端口分流批量实测出口 IP 与延迟（限制单次最多 MaxProxyBatchTestTargets 项）。
func ProxyTargetsTest(ctx context.Context, targets []string) ([]proxyengine.NodeTestResult, error) {
	if len(targets) == 0 {
		return nil, errors.New("at least one target is required")
	}
	if len(targets) > MaxProxyBatchTestTargets {
		return nil, fmt.Errorf("at most %d targets can be tested per request", MaxProxyBatchTestTargets)
	}

	rt := getProxyManager().SnapshotRuntime()
	if !rt.Enabled || !rt.Running || rt.ListenPort <= 0 || rt.AuthPassword == "" {
		return nil, errors.New("sing-box proxy engine is not running")
	}

	results := make([]proxyengine.NodeTestResult, len(targets))
	var wg sync.WaitGroup
	for i, rawTarget := range targets {
		kind, authUser, parseErr := model.ParseProxyTarget(rawTarget)
		if parseErr != nil {
			results[i] = proxyengine.NodeTestResult{AuthUser: rawTarget, LatencyMS: -1, Error: parseErr.Error()}
			continue
		}
		if _, ok := rt.ActiveUsers[authUser]; !ok {
			results[i] = proxyengine.NodeTestResult{AuthUser: authUser, LatencyMS: -1, Error: "target is not active in sing-box"}
			continue
		}
		wg.Add(1)
		go func(idx int, k, user string) {
			defer wg.Done()
			res := proxyengine.TestExitThroughSinglePort(ctx, rt.ListenPort, user, rt.AuthPassword)
			results[idx] = res
			if k == "node" {
				now := time.Now()
				updates := map[string]any{
					"last_latency_ms": res.LatencyMS,
					"last_checked_at": &now,
				}
				if res.OK && res.ExitIP != "" {
					updates["last_exit_ip"] = res.ExitIP
				}
				_ = db.GetDB().WithContext(context.Background()).
					Model(&model.ProxyNode{}).
					Where("node_key = ?", user).
					Updates(updates).Error
			}
		}(i, kind, authUser)
	}
	wg.Wait()
	return results, nil
}

// ResolveChannelHTTPClient 按「Key 级 > 渠道级 > 全局系统代理 > 直连」统一解析并返回上游 HTTP 客户端。
// 第二个返回值非 nil 时表示一次性独占客户端（如未保存草稿手动代理），调用方用完须关闭空闲连接；
// sing-box 单端口节点与稳定代理地址走 rhttp.GetPooled LRU 缓存池，按完整 proxyURL 隔离不同 Key/出口。
func ResolveChannelHTTPClient(channel model.Channel, key *model.ChannelKey) (*http.Client, func(), error) {
	globalProxy, _ := SettingGetString(model.SettingKeyProxyURL)
	rt := getProxyManager().SnapshotRuntime()

	resolved, err := proxyengine.ResolveEffectiveProxy(proxyengine.ResolveInput{
		Channel:        channel,
		ChannelKey:     key,
		GlobalProxyURL: globalProxy,
		Runtime:        rt,
		NodeLookup:     lookupProxyNodeCached,
	})
	if err != nil {
		return nil, nil, errors.New(SanitizeProxyText(err.Error()))
	}

	switch resolved.Mode {
	case model.ProxyModeDirect:
		client, err := rhttp.Direct()
		return client, nil, err
	case model.ProxyModeSystem:
		client, err := rhttp.Proxy()
		return client, nil, err
	case model.ProxyModeManual, model.ProxyModeNode:
		client, err := rhttp.GetPooled(resolved.ProxyURL)
		if err != nil {
			return nil, nil, errors.New(SanitizeProxyText(err.Error()))
		}
		return client, nil, nil
	default:
		return nil, nil, fmt.Errorf("unsupported resolved proxy mode: %q", resolved.Mode)
	}
}

var urlCredRegex = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^/\s@]+)(@)`)

// SanitizeProxyText 统一脱敏错误与日志文本中的 sing-box 内部密码、URL 凭据以及显式传入的敏感订阅 URL。
func SanitizeProxyText(text string, extraSecrets ...string) string {
	if text == "" {
		return ""
	}
	out := urlCredRegex.ReplaceAllString(text, "${1}[REDACTED]${3}")
	if pw, err := SettingGetString(model.SettingKeySingboxAuthPassword); err == nil && pw != "" {
		out = strings.ReplaceAll(out, pw, "[REDACTED]")
	}
	for _, secret := range extraSecrets {
		if trimmed := strings.TrimSpace(secret); trimmed != "" {
			out = strings.ReplaceAll(out, trimmed, model.MaskSubscriptionURL(trimmed))
		}
	}
	return out
}

func validateSubscriptionURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("subscription url is required")
	}
	if strings.Contains(trimmed, "[REDACTED]") || strings.Contains(trimmed, "****") {
		return "", errors.New("subscription url cannot contain masked placeholder")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "", errors.New("invalid subscription url")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("subscription url must use http or https")
	}
	return trimmed, nil
}

func ensureSingboxAuthPassword(ctx context.Context) (string, error) {
	if current, err := SettingGetString(model.SettingKeySingboxAuthPassword); err == nil && strings.TrimSpace(current) != "" {
		return strings.TrimSpace(current), nil
	}
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate sing-box auth password: %w", err)
	}
	secret := hex.EncodeToString(buf[:])
	if err := setSettingUpsert(ctx, model.SettingKeySingboxAuthPassword, secret); err != nil {
		return "", err
	}
	return secret, nil
}

func setSettingUpsert(ctx context.Context, key model.SettingKey, value string) error {
	if err := SettingSetString(key, value); err == nil {
		return nil
	}
	setting := model.Setting{Key: key, Value: value}
	if err := db.GetDB().WithContext(ctx).Save(&setting).Error; err != nil {
		return fmt.Errorf("save setting %s: %w", key, err)
	}
	settingCache.Set(key, value)
	return nil
}

func getSingboxListenPort() int {
	if port, err := SettingGetInt(model.SettingKeySingboxListenPort); err == nil && port >= 1024 && port <= 65535 {
		return port
	}
	return model.DefaultSingboxListenPort
}

func getSingboxURLTestInterval() string {
	if raw, err := SettingGetString(model.SettingKeySingboxURLTestInterval); err == nil && strings.TrimSpace(raw) != "" {
		return strings.TrimSpace(raw)
	}
	return model.DefaultSingboxURLTestInterval
}

func loadEnabledActiveProxyNodes(ctx context.Context) ([]model.ProxyNode, map[uint]string, error) {
	var subs []model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).Where("enabled = ?", true).Find(&subs).Error; err != nil {
		return nil, nil, fmt.Errorf("load enabled subscriptions: %w", err)
	}
	if len(subs) == 0 {
		return []model.ProxyNode{}, map[uint]string{}, nil
	}
	subIDs := make([]uint, 0, len(subs))
	subNames := make(map[uint]string, len(subs))
	for _, s := range subs {
		subIDs = append(subIDs, s.ID)
		subNames[s.ID] = s.Name
	}

	var nodes []model.ProxyNode
	if err := db.GetDB().WithContext(ctx).
		Where("subscription_id IN ? AND status = ?", subIDs, model.ProxyNodeStatusActive).
		Find(&nodes).Error; err != nil {
		return nil, nil, fmt.Errorf("load active proxy nodes: %w", err)
	}
	return nodes, subNames, nil
}

func reloadProxyNodeCache(ctx context.Context) error {
	var rows []model.ProxyNode
	if err := db.GetDB().WithContext(ctx).
		Select("id, subscription_id, node_key, name, protocol, server, port, region, status").
		Find(&rows).Error; err != nil {
		return err
	}
	next := make(map[string]model.ProxyNode, len(rows))
	for _, r := range rows {
		next[r.NodeKey] = r
	}
	proxyNodeCacheMu.Lock()
	proxyNodeCache = next
	proxyNodeCacheMu.Unlock()
	return nil
}

func lookupProxyNodeCached(nodeKey string) (model.ProxyNode, bool) {
	proxyNodeCacheMu.RLock()
	node, ok := proxyNodeCache[nodeKey]
	proxyNodeCacheMu.RUnlock()
	if ok {
		return node, true
	}
	// 缓存未命中时查库兜底（如单元测试直接插入表行）。
	if conn := db.GetDB(); conn != nil {
		var row model.ProxyNode
		if err := conn.Select("id, subscription_id, node_key, name, protocol, server, port, region, status").
			Where("node_key = ?", nodeKey).First(&row).Error; err == nil {
			proxyNodeCacheMu.Lock()
			proxyNodeCache[nodeKey] = row
			proxyNodeCacheMu.Unlock()
			return row, true
		}
	}
	return model.ProxyNode{}, false
}

// IsChannelOrKeyProxyMissing 判断渠道或其任意启用凭据绑定的订阅节点/自动容灾组是否已失效，供渠道列表展示告警徽标。
func IsChannelOrKeyProxyMissing(channel *model.Channel) bool {
	if channel == nil {
		return false
	}
	checkTarget := func(mode, target string) bool {
		normalizedMode, err := model.NormalizeChannelProxyMode(mode)
		if err != nil || normalizedMode != model.ProxyModeNode {
			return false
		}
		kind, key, err := model.ParseProxyTarget(target)
		if err != nil || key == "" {
			return true
		}
		proxyNodeCacheMu.RLock()
		defer proxyNodeCacheMu.RUnlock()
		if kind == "node" {
			n, ok := proxyNodeCache[key]
			return !ok || n.Status != model.ProxyNodeStatusActive
		}
		if kind == "group" {
			var active []model.ProxyNode
			for _, n := range proxyNodeCache {
				if n.Status == model.ProxyNodeStatusActive {
					active = append(active, n)
				}
			}
			for _, grp := range proxyengine.DeriveURLTestGroups(active, nil) {
				if grp.AuthUser == key || grp.Target == target {
					return false
				}
			}
			return true
		}
		return true
	}

	if checkTarget(channel.ProxyMode, channel.ProxyTarget) {
		return true
	}
	for _, k := range channelKeyCache.GetAll() {
		if k.ChannelID != channel.ID || !k.Enabled {
			continue
		}
		keyMode, err := model.NormalizeKeyProxyMode(k.ProxyMode)
		if err == nil && keyMode == model.ProxyModeNode && checkTarget(model.ProxyModeNode, k.ProxyTarget) {
			return true
		}
	}
	return false
}

func recordSubscriptionError(ctx context.Context, sub *model.ProxySubscription, errMsg string) {
	sub.LastError = errMsg
	_ = db.GetDB().WithContext(ctx).Model(&model.ProxySubscription{}).
		Where("id = ?", sub.ID).
		Update("last_error", errMsg).Error
}

func toProxySubscriptionView(sub model.ProxySubscription, refChannels, refKeys int) ProxySubscriptionView {
	return ProxySubscriptionView{
		ID:                    sub.ID,
		Name:                  sub.Name,
		MaskedURL:             model.MaskSubscriptionURL(sub.URL),
		Enabled:               sub.Enabled,
		FetchViaProxy:         sub.FetchViaProxy,
		UserAgent:             sub.UserAgent,
		UpdateIntervalMinutes: sub.UpdateIntervalMinutes,
		NodeCount:             sub.NodeCount,
		SkippedCount:          sub.SkippedCount,
		UploadBytes:           sub.UploadBytes,
		DownloadBytes:         sub.DownloadBytes,
		TotalBytes:            sub.TotalBytes,
		ExpireAt:              sub.ExpireAt,
		LastSyncedAt:          sub.LastSyncedAt,
		LastError:             sub.LastError,
		ReferencedChannels:    refChannels,
		ReferencedKeys:        refKeys,
		CreatedAt:             sub.CreatedAt,
		UpdatedAt:             sub.UpdatedAt,
	}
}

func countSubscriptionReferences(ctx context.Context) (map[uint]int, map[uint]int) {
	chCounts := make(map[uint]int)
	keyCounts := make(map[uint]int)

	var nodes []struct {
		SubscriptionID uint
		NodeKey        string
	}
	_ = db.GetDB().WithContext(ctx).Table("proxy_nodes").Select("subscription_id, node_key").Find(&nodes)
	nodeToSub := make(map[string]uint, len(nodes))
	for _, n := range nodes {
		nodeToSub[n.NodeKey] = n.SubscriptionID
	}

	resolveSubID := func(target string) uint {
		kind, authUser, err := model.ParseProxyTarget(target)
		if err != nil {
			return 0
		}
		if kind == "node" {
			return nodeToSub[authUser]
		}
		if strings.HasPrefix(authUser, "g_sub") {
			rest := strings.TrimPrefix(authUser, "g_sub")
			parts := strings.SplitN(rest, "_", 2)
			if len(parts) == 2 {
				var id uint
				if _, scanErr := fmt.Sscanf(parts[0], "%d", &id); scanErr == nil {
					return id
				}
			}
		}
		return 0
	}

	for _, ch := range channelCache.GetAll() {
		if ch.ProxyMode == model.ProxyModeNode && ch.ProxyTarget != "" {
			if subID := resolveSubID(ch.ProxyTarget); subID > 0 {
				chCounts[subID]++
			}
		}
	}
	for _, k := range channelKeyCache.GetAll() {
		if k.ProxyMode == model.ProxyModeNode && k.ProxyTarget != "" {
			if subID := resolveSubID(k.ProxyTarget); subID > 0 {
				keyCounts[subID]++
			}
		}
	}

	return chCounts, keyCounts
}

// ListProxySubscriptionNames 供测试或辅助查询按 ID 返回排序的订阅名。
func ListProxySubscriptionNames(ctx context.Context) ([]string, error) {
	var subs []model.ProxySubscription
	if err := db.GetDB().WithContext(ctx).Order("id ASC").Find(&subs).Error; err != nil {
		return nil, err
	}
	names := make([]string, 0, len(subs))
	for _, s := range subs {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return names, nil
}
