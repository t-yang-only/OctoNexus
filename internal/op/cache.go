package op

import (
	"context"
	"fmt"
	"time"
)

func InitCache() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := settingRefreshCache(ctx); err != nil {
		return fmt.Errorf("setting refresh cache error: %v", err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		return fmt.Errorf("channel refresh cache error: %v", err)
	}
	if err := groupRefreshCache(ctx); err != nil {
		return fmt.Errorf("group refresh cache error: %v", err)
	}
	if err := apiKeyRefreshCache(ctx); err != nil {
		return fmt.Errorf("api key refresh cache error: %v", err)
	}
	if err := llmRefreshCache(ctx); err != nil {
		return fmt.Errorf("llm refresh cache error: %v", err)
	}
	if err := statsRefreshCache(ctx); err != nil {
		return fmt.Errorf("stats refresh cache error: %v", err)
	}
	if err := statsMonitorRefreshCache(ctx); err != nil {
		return fmt.Errorf("stats monitor refresh cache error: %v", err)
	}
	// 日志写库协程随缓存初始化一并启动, 之后转发的请求才有地方投递记录。
	RequestLogInit()
	return nil
}

func SaveCache() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// 先把待写日志刷盘, 再保存统计快照, 避免退出前丢记录。
	if err := RequestLogFlush(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	if err := StatsSiteModelHourlySaveDB(ctx); err != nil {
		return err
	}
	if err := StatsSaveDB(ctx); err != nil {
		return err
	}
	return nil
}
