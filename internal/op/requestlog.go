package op

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
)

// 请求日志的落库参数。
// 转发路径只做一次非阻塞投递, 真正的写库由独立协程批量完成, 避免数据库抖动拖慢请求。
const (
	requestLogQueueSize     = 4096        // 待写队列容量, 满时丢弃并计数, 宁可丢日志也不阻塞转发。
	requestLogBatchSize     = 200         // 单批写入行数, 兼顾写入效率与参数上限。
	requestLogFlushInterval = time.Second // 最长攒批时间, 决定日志出现在列表中的延迟。
	requestLogBodyLimit     = 512 * 1024  // 单个请求体或响应体的保留上限, 超出部分截断。
	requestLogURLLimit      = 2048        // 实际出站地址的保留上限, 与数据库列宽保持一致。
	defaultLogRetentionDays = 7           // 未配置时的默认保留天数。
	defaultLogPageSize      = 30          // 未指定分页大小时的默认条数。
	maxLogPageSize          = 200         // 单页最大条数, 防止一次拉取过多正文。
)

var (
	requestLogQueue   chan *model.RequestLog
	requestLogFlushCh chan chan struct{}
	requestLogOnce    sync.Once
	requestLogDropped int64      // 已丢弃的日志条数, 由写库协程定期清零并告警。
	requestLogMu      sync.Mutex // 保护丢弃计数的累加与读取。
)

// RequestLogInit 启动日志写库协程; 重复调用无副作用。
func RequestLogInit() {
	requestLogOnce.Do(func() {
		requestLogQueue = make(chan *model.RequestLog, requestLogQueueSize)
		requestLogFlushCh = make(chan chan struct{})
		go requestLogWriteLoop()
	})
}

// RequestLogEnqueue 把一条已完成的请求投递给写库协程; 队列满时丢弃, 绝不阻塞调用方。
func RequestLogEnqueue(entry *model.RequestLog) {
	if entry == nil {
		return
	}
	entry.RequestBody = model.TextBody(compactLogBody(string(entry.RequestBody)))
	entry.ResponseBody = model.TextBody(compactLogBody(string(entry.ResponseBody)))
	entry.EffectiveRequestBody = model.TextBody(compactLogBody(string(entry.EffectiveRequestBody)))
	entry.EffectiveRequestHeaders = model.TextBody(compactLogBody(string(entry.EffectiveRequestHeaders)))
	entry.EffectiveRequestURL = truncateLogURL(entry.EffectiveRequestURL)
	entry.UpstreamResponseBody = model.TextBody(compactLogBody(string(entry.UpstreamResponseBody)))
	if requestLogQueue == nil {
		// 未初始化时直接落库, 保证早期请求也有记录。
		requestLogPersist([]*model.RequestLog{entry})
		return
	}
	select {
	case requestLogQueue <- entry:
	default:
		requestLogMu.Lock()
		requestLogDropped++
		requestLogMu.Unlock()
	}
}

// requestLogWriteLoop 按条数或时间攒批写库, 并响应显式刷盘请求。
func requestLogWriteLoop() {
	ticker := time.NewTicker(requestLogFlushInterval)
	defer ticker.Stop()

	batch := make([]*model.RequestLog, 0, requestLogBatchSize)
	flush := func() {
		if len(batch) > 0 {
			requestLogPersist(batch)
			batch = batch[:0]
		}
		requestLogMu.Lock()
		dropped := requestLogDropped
		requestLogDropped = 0
		requestLogMu.Unlock()
		if dropped > 0 {
			log.Warnf("request log queue full, dropped %d entries", dropped)
		}
	}
	// drain 把队列里当前已积压的记录全部并入批次, 每满一批立即写库。
	drain := func() {
		for {
			select {
			case entry := <-requestLogQueue:
				batch = append(batch, entry)
				if len(batch) >= requestLogBatchSize {
					requestLogPersist(batch)
					batch = batch[:0]
				}
			default:
				return
			}
		}
	}

	for {
		select {
		case entry := <-requestLogQueue:
			batch = append(batch, entry)
			if len(batch) >= requestLogBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case done := <-requestLogFlushCh:
			// 先清空队列再刷已有批次, 保证调用方在返回时此前投递的日志都已写库。
			drain()
			flush()
			close(done)
		}
	}
}

// RequestLogFlush 把队列与批次中剩余的日志立即写库, 供进程退出或测试同步等待。
func RequestLogFlush(ctx context.Context) error {
	if requestLogQueue == nil || requestLogFlushCh == nil {
		return nil
	}
	done := make(chan struct{})
	select {
	case requestLogFlushCh <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func requestLogPersist(entries []*model.RequestLog) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn := db.GetDB()
	if conn == nil {
		log.Errorf("request log persist failed: database is not initialized")
		return
	}
	if err := conn.WithContext(ctx).CreateInBatches(entries, requestLogBatchSize).Error; err != nil {
		log.Errorf("request log persist failed: %v", err)
	}
}

// compactLogBody 对正文做落库前处理: 二进制正文改成占位串避免乱码与无效 UTF-8 入库,
// 超长文本按字节上限截断。
func compactLogBody(body string) string {
	if body == "" {
		return ""
	}
	if strings.IndexByte(body, 0) >= 0 || !utf8.ValidString(body) {
		return fmt.Sprintf("<binary body omitted: %d bytes>", len(body))
	}
	return truncateLogBody(body)
}

// truncateLogBody 按字节截断正文, 并回退到 UTF-8 字符边界避免切断多字节字符。
func truncateLogBody(body string) string {
	if len(body) <= requestLogBodyLimit {
		return body
	}
	cut := requestLogBodyLimit
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return body[:cut] + "\n...(truncated)"
}

// truncateLogURL 按字节上限截断实际出站地址, 并回退到 UTF-8 字符边界避免切断多字节字符。
func truncateLogURL(value string) string {
	if len(value) <= requestLogURLLimit {
		return value
	}
	const marker = "...(truncated)"
	cut := requestLogURLLimit - len(marker)
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + marker
}

// escapeLike 转义 LIKE 的通配符, 使关键字按字面匹配。
func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

// requestLogQuery 按筛选条件构造查询; 返回值每次都从 Model 重新起链, 便于计数与取页各用一次。
// includeCleared 为 false 时只返回未清空的历史条目; 汇总统计传 true, 保留已清空条目的统计信息。
func requestLogQuery(ctx context.Context, filter model.LogQuery, withBody bool, includeCleared bool) *gorm.DB {
	conn := db.GetDB().WithContext(ctx).Model(&model.RequestLog{})
	if !includeCleared {
		conn = conn.Where("cleared = ?", false)
	}
	if filter.StartAt > 0 {
		conn = conn.Where("started_at >= ?", time.Unix(filter.StartAt, 0))
	}
	if filter.EndAt > 0 {
		conn = conn.Where("started_at <= ?", time.Unix(filter.EndAt, 0))
	}
	if filter.Status != "" {
		conn = conn.Where("status = ?", filter.Status)
	}
	if filter.Model != "" {
		conn = conn.Where("model = ?", filter.Model)
	}
	if filter.Channel != "" {
		conn = conn.Where("channel_name = ?", filter.Channel)
	}
	if len(filter.ChannelIDs) > 0 {
		conn = conn.Where("channel_id IN ?", filter.ChannelIDs)
	}
	if filter.APIKeyID > 0 {
		conn = conn.Where("api_key_id = ?", filter.APIKeyID)
	}
	if keyword := strings.TrimSpace(filter.Keyword); keyword != "" {
		like := "%" + escapeLike(keyword) + "%"
		// 整体加括号, 否则与其他条件并列时 OR 会越过 AND 的边界。
		conn = conn.Where(
			"(model LIKE ? OR target_model LIKE ? OR channel_name LIKE ? OR target_channel_key LIKE ? OR api_key_name LIKE ? OR client_ip LIKE ? OR client_type LIKE ? OR error LIKE ?)",
			like, like, like, like, like, like, like, like,
		)
	}
	if !withBody {
		// 列表只返回概览字段, 详情大字段一律不下发也不读取, 避免分页查询拖动大列。
		conn = conn.Omit(
			"request_body", "response_body",
			"effective_request_body", "effective_request_headers", "effective_request_url", "upstream_response_body",
		)
	}
	return conn
}

func normalizeLogPaging(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = defaultLogPageSize
	}
	if pageSize > maxLogPageSize {
		pageSize = maxLogPageSize
	}
	return page, pageSize
}

// RequestLogList 按条件分页返回日志, 不含请求与响应正文。
func RequestLogList(ctx context.Context, filter model.LogQuery) (*model.LogListResult, error) {
	page, pageSize := normalizeLogPaging(filter.Page, filter.PageSize)

	var total int64
	if err := requestLogQuery(ctx, filter, false, false).Count(&total).Error; err != nil {
		return nil, fmt.Errorf("count request logs: %w", err)
	}

	items := make([]model.RequestLog, 0, pageSize)
	if total > 0 {
		if err := requestLogQuery(ctx, filter, false, false).
			Order("started_at DESC").Order("id DESC").
			Offset((page - 1) * pageSize).Limit(pageSize).
			Find(&items).Error; err != nil {
			return nil, fmt.Errorf("list request logs: %w", err)
		}
	}

	return &model.LogListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// RequestLogDetail 读取单条日志的完整内容, 含请求体与响应体。
func RequestLogDetail(ctx context.Context, id uint64) (*model.RequestLogDetail, error) {
	var entry model.RequestLog
	if err := db.GetDB().WithContext(ctx).Where("id = ?", id).First(&entry).Error; err != nil {
		return nil, err
	}
	return &model.RequestLogDetail{
		RequestLog:              entry,
		RequestBody:             entry.RequestBody,
		ResponseBody:            entry.ResponseBody,
		EffectiveRequestBody:    entry.EffectiveRequestBody,
		EffectiveRequestHeaders: entry.EffectiveRequestHeaders,
		EffectiveRequestURL:     entry.EffectiveRequestURL,
		UpstreamResponseBody:    entry.UpstreamResponseBody,
	}, nil
}

// RequestLogResponseBody 按日志主键读取响应体, 供详情弹窗在不加载请求体的情况下展示响应。
func RequestLogResponseBody(ctx context.Context, id uint64) (string, error) {
	var entry model.RequestLog
	if err := db.GetDB().WithContext(ctx).Select("response_body").Where("id = ?", id).First(&entry).Error; err != nil {
		return "", err
	}
	return string(entry.ResponseBody), nil
}

// RequestLogBodies 按进程内请求 ID 读取最近一条日志的正文, 供实时卡片在记录已移出内存后仍能展开详情。
func RequestLogBodies(ctx context.Context, requestID uint64) (requestBody, responseBody string) {
	var entry model.RequestLog
	err := db.GetDB().WithContext(ctx).
		Select("request_body", "response_body").
		Where("request_id = ?", requestID).
		Order("id DESC").Limit(1).
		First(&entry).Error
	if err != nil {
		return "", ""
	}
	return string(entry.RequestBody), string(entry.ResponseBody)
}

// logSummaryRow 承接一次聚合查询的结果。
// 耗时一律取纳秒原值, 除法在 Go 侧完成: MySQL 的整数相除会返回小数, 交给数据库换算再扫描进 int64 会失败。
type logSummaryRow struct {
	Requests       int64
	Success        int64
	Failed         int64
	Canceled       int64
	InputToken     int64
	CachedToken    int64
	OutputToken    int64
	Cost           float64
	WaitTimeNS     int64
	FirstTokenNS   int64
	FirstTokenHits int64
	ChannelCount   int64
	ModelCount     int64
}

// logBucketRow 承接按维度聚合的一行, 耗时同样是纳秒原值。
type logBucketRow struct {
	Name       string
	Requests   int64
	Success    int64
	Failed     int64
	Input      int64
	Cached     int64
	Output     int64
	Cost       float64
	WaitTimeNS int64
}

// toLogBuckets 把聚合行换算成对外结构, 统一把纳秒折算为毫秒。
func toLogBuckets(rows []logBucketRow) []model.LogBucket {
	buckets := make([]model.LogBucket, 0, len(rows))
	for _, row := range rows {
		buckets = append(buckets, model.LogBucket{
			Name:     row.Name,
			Requests: row.Requests,
			Success:  row.Success,
			Failed:   row.Failed,
			Input:    row.Input,
			Cached:   row.Cached,
			Output:   row.Output,
			Cost:     row.Cost,
			WaitTime: row.WaitTimeNS / int64(time.Millisecond),
		})
	}
	return buckets
}

// RequestLogSummary 按同一组筛选条件汇总调用数据, 供日志页顶部的统计与排行使用。
// 汇总包含已清空历史的记录(cleared=true), 因此清空历史后统计与按天趋势仍保留。
func RequestLogSummary(ctx context.Context, filter model.LogQuery) (*model.LogSummary, error) {
	var row logSummaryRow
	if err := requestLogQuery(ctx, filter, false, true).Select(`
		COUNT(*) AS requests,
		COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0) AS success,
		COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) AS failed,
		COALESCE(SUM(CASE WHEN status = 'canceled' THEN 1 ELSE 0 END), 0) AS canceled,
		COALESCE(SUM(prompt_tokens), 0) AS input_token,
		COALESCE(SUM(cached_tokens), 0) AS cached_token,
		COALESCE(SUM(completion_tokens), 0) AS output_token,
		COALESCE(SUM(cost), 0) AS cost,
		COALESCE(SUM(duration), 0) AS wait_time_ns,
		COALESCE(SUM(first_token_duration), 0) AS first_token_ns,
		COALESCE(SUM(CASE WHEN first_token_duration > 0 THEN 1 ELSE 0 END), 0) AS first_token_hits,
		COUNT(DISTINCT channel_name) AS channel_count,
		COUNT(DISTINCT target_model) AS model_count
	`).Scan(&row).Error; err != nil {
		return nil, fmt.Errorf("summarize request logs: %w", err)
	}

	summary := &model.LogSummary{
		Requests:     row.Requests,
		Success:      row.Success,
		Failed:       row.Failed,
		Canceled:     row.Canceled,
		InputToken:   row.InputToken,
		CachedToken:  row.CachedToken,
		OutputToken:  row.OutputToken,
		Cost:         row.Cost,
		WaitTime:     row.WaitTimeNS / int64(time.Millisecond),
		ChannelCount: row.ChannelCount,
		ModelCount:   row.ModelCount,
		ByModel:      make([]model.LogBucket, 0),
		ByChannel:    make([]model.LogBucket, 0),
		ByDay:        make([]model.LogDayPoint, 0),
	}
	if row.Requests > 0 {
		summary.AvgWaitTime = row.WaitTimeNS / row.Requests / int64(time.Millisecond)
	}
	if row.FirstTokenHits > 0 {
		summary.FirstTokenTime = row.FirstTokenNS / row.FirstTokenHits / int64(time.Millisecond)
	}
	if row.Requests == 0 {
		return summary, nil
	}
	// 时间范围单独取首尾两行: 聚合函数在各方言下把时间返回成字符串, 直接扫描进 time.Time 不可移植。
	if first, err := requestLogEdge(ctx, filter, true, true); err == nil {
		summary.FirstStartedAt = first
	}
	if last, err := requestLogEdge(ctx, filter, false, true); err == nil {
		summary.LastStartedAt = last
	}

	bucketSelect := `
		%s AS name,
		COUNT(*) AS requests,
		COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0) AS success,
		COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) AS failed,
		COALESCE(SUM(prompt_tokens), 0) AS input,
		COALESCE(SUM(cached_tokens), 0) AS cached,
		COALESCE(SUM(completion_tokens), 0) AS output,
		COALESCE(SUM(cost), 0) AS cost,
		COALESCE(SUM(duration), 0) AS wait_time_ns
	`

	modelBuckets := make([]logBucketRow, 0)
	channelBuckets := make([]logBucketRow, 0)
	if err := requestLogQuery(ctx, filter, false, true).
		Select(fmt.Sprintf(bucketSelect, "target_model")).
		Group("target_model").Order("requests DESC").Limit(10).
		Scan(&modelBuckets).Error; err != nil {
		return nil, fmt.Errorf("summarize request logs by model: %w", err)
	}
	if err := requestLogQuery(ctx, filter, false, true).
		Select(fmt.Sprintf(bucketSelect, "channel_name")).
		Group("channel_name").Order("requests DESC").Limit(10).
		Scan(&channelBuckets).Error; err != nil {
		return nil, fmt.Errorf("summarize request logs by channel: %w", err)
	}
	summary.ByModel = toLogBuckets(modelBuckets)
	summary.ByChannel = toLogBuckets(channelBuckets)

	// 按天聚合交给数据库, 但日期表达式必须按方言选:
	// MySQL 在 parseTime=True 下把 DATE() 的结果扫成 time.Time, 再转字符串会变成 RFC3339, 前端拿到就不是 yyyyMMdd 了。
	dayExpr := logDayExpression(db.GetDB().Dialector.Name())
	type dayRow struct {
		Date       string
		Requests   int64
		Success    int64
		Failed     int64
		Input      int64
		Output     int64
		Cost       float64
		WaitTimeNS int64
	}
	days := make([]dayRow, 0)
	if err := requestLogQuery(ctx, filter, false, true).
		Select(fmt.Sprintf(`
			%s AS date,
			COUNT(*) AS requests,
			COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0) AS success,
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) AS failed,
			COALESCE(SUM(prompt_tokens), 0) AS input,
			COALESCE(SUM(completion_tokens), 0) AS output,
			COALESCE(SUM(cost), 0) AS cost,
			COALESCE(SUM(duration), 0) AS wait_time_ns
		`, dayExpr)).
		Group(dayExpr).Order("date ASC").Limit(400).
		Scan(&days).Error; err != nil {
		return nil, fmt.Errorf("summarize request logs by day: %w", err)
	}
	for _, day := range days {
		summary.ByDay = append(summary.ByDay, model.LogDayPoint{
			Date:     strings.ReplaceAll(day.Date, "-", ""),
			Requests: day.Requests,
			Success:  day.Success,
			Failed:   day.Failed,
			Input:    day.Input,
			Output:   day.Output,
			Cost:     day.Cost,
			WaitTime: day.WaitTimeNS / int64(time.Millisecond),
		})
	}
	return summary, nil
}

// requestLogEdge 取筛选结果里最早或最晚一条的开始时间, 无数据时返回 0。
func requestLogEdge(ctx context.Context, filter model.LogQuery, oldest bool, includeCleared bool) (int64, error) {
	var entry model.RequestLog
	conn := requestLogQuery(ctx, filter, false, includeCleared).Select("started_at")
	if oldest {
		conn = conn.Order("started_at ASC").Limit(1)
	} else {
		conn = conn.Order("started_at DESC").Limit(1)
	}
	if err := conn.Find(&entry).Error; err != nil {
		return 0, err
	}
	if entry.StartedAt.IsZero() {
		return 0, nil
	}
	return entry.StartedAt.Unix(), nil
}

// RequestLogStats 返回存量日志的条数与时间范围; 已清空的历史条目不再计入存量。
func RequestLogStats(ctx context.Context) (*model.LogStats, error) {
	var total int64
	if err := db.GetDB().WithContext(ctx).Model(&model.RequestLog{}).Where("cleared = ?", false).Count(&total).Error; err != nil {
		return nil, fmt.Errorf("count request logs: %w", err)
	}

	stats := &model.LogStats{Total: total, Retention: RequestLogRetentionDays()}
	if total == 0 {
		return stats, nil
	}
	emptyFilter := model.LogQuery{}
	if oldest, err := requestLogEdge(ctx, emptyFilter, true, false); err == nil {
		stats.OldestAt = oldest
	}
	if newest, err := requestLogEdge(ctx, emptyFilter, false, false); err == nil {
		stats.NewestAt = newest
	}
	return stats, nil
}

// RequestLogClear 清空历史记录: 将条目从历史列表隐藏并释放正文占用的空间, 但保留聚合所需的指标,
// 因此日志页的统计信息不会随清空归零。返回本次清空的条数。
func RequestLogClear(ctx context.Context) (int64, error) {
	result := db.GetDB().WithContext(ctx).
		Model(&model.RequestLog{}).
		Where("cleared = ?", false).
		Updates(map[string]any{
			"cleared":                   true,
			"request_body":              "",
			"response_body":             "",
			"effective_request_body":    "",
			"effective_request_headers": "",
			"effective_request_url":     "",
			"upstream_response_body":    "",
		})
	if result.Error != nil {
		return 0, fmt.Errorf("clear request logs: %w", result.Error)
	}
	return result.RowsAffected, nil
}

// RequestLogDeleteBefore 删除指定时间点之前的日志, 返回删除条数。
func RequestLogDeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	result := db.GetDB().WithContext(ctx).
		Where("started_at < ?", before).
		Delete(&model.RequestLog{})
	if result.Error != nil {
		return 0, fmt.Errorf("delete request logs before %s: %w", before.Format(time.RFC3339), result.Error)
	}
	return result.RowsAffected, nil
}

// RequestLogRetentionDays 读取日志保留天数; 未配置时使用默认值, 返回 0 表示永久保留。
func RequestLogRetentionDays() int {
	days, err := SettingGetInt(model.SettingKeyLogRetentionDays)
	if err != nil || days < 0 {
		return defaultLogRetentionDays
	}
	return days
}

// requestLogCutoffAt 计算清理截止时间, 早于该时间的日志会被删除。
// 保留期按自然日计算: 截止点为本地今天零点回退 days 天, 清理结果只随日期变化,
// 与任务在一天内的哪个时刻执行无关。days<=0 表示永久保留, 调用方不应使用该截止点。
func requestLogCutoffAt(days int, now time.Time) time.Time {
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return midnight.AddDate(0, 0, -days)
}

// requestLogCutoff 按当前时间计算清理截止时间。
func requestLogCutoff(days int) time.Time {
	return requestLogCutoffAt(days, time.Now())
}

// RequestLogCleanup 按保留天数清理过期日志, 返回删除条数与生效的保留天数(0 表示永久保留)。
func RequestLogCleanup(ctx context.Context) (int64, int, error) {
	days := RequestLogRetentionDays()
	if days <= 0 {
		return 0, 0, nil
	}
	deleted, err := RequestLogDeleteBefore(ctx, requestLogCutoff(days))
	if err != nil {
		return 0, days, err
	}
	return deleted, days, nil
}

// RequestLogCleanupTask 按保留天数清理过期日志, 由定时任务调用。
func RequestLogCleanupTask() {
	days := RequestLogRetentionDays()
	if days <= 0 {
		return
	}
	cutoff := requestLogCutoff(days)
	deleted, err := RequestLogDeleteBefore(context.Background(), cutoff)
	if err != nil {
		log.Errorf("request log cleanup failed: %v", err)
		return
	}
	if deleted > 0 {
		log.Infof("request log cleanup removed %d entries older than %s", deleted, cutoff.Format(time.RFC3339))
	}
}

// logDayExpression 返回按天分组的日期表达式, 统一产出 YYYY-MM-DD 字符串。
// SQLite 的 DATE() 与 MySQL 的 DATE_FORMAT() 都返回字符串, 只有 MySQL 需要显式格式化;
// PostgreSQL 没有 DATE() 函数, 用 to_char。
func logDayExpression(dialect string) string {
	switch dialect {
	case "mysql":
		return "DATE_FORMAT(started_at, '%Y-%m-%d')"
	case "postgres", "postgresql":
		return "to_char(started_at, 'YYYY-MM-DD')"
	default:
		return "DATE(started_at)"
	}
}
