package relay

import (
	"context"
	"sync"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// keyConcurrencyLimiter 按渠道凭据 ID 管理在途上游请求数, 并在任意槽释放时唤醒等待者。
// 在途计数与上限判定在同一把锁内完成, 上限在每次 TryAcquire 时由调用方传入,
// 因此运行期修改凭据上限会立即作用于后续请求; 在途计数始终按实际占用增减, 不随上限变化漂移。
// 唤醒采用广播通道代次: 每次释放关闭当前通道并换代, 等待者在尝试选路前取得快照,
// 选路失败后等待该通道, 既无需逐等待者注册清理, 也不会因为释放发生在尝试与等待之间而丢失唤醒。
type keyConcurrencyLimiter struct {
	mu     sync.Mutex    // 保护在途计数与唤醒通道。
	active map[int]int   // 按凭据 ID 统计的在途请求数; 归零时删除条目避免泄漏。
	wake   chan struct{} // 下一次释放时关闭的广播通道。
}

// newKeyConcurrencyLimiter 创建独立的凭据并发限制器。
func newKeyConcurrencyLimiter() *keyConcurrencyLimiter {
	return &keyConcurrencyLimiter{
		active: make(map[int]int),
		wake:   make(chan struct{}),
	}
}

// TryAcquire 尝试为指定凭据预占一个在途名额。
// limit <= 0 表示不限制并发, 仍会记录在途数, 使运行期调整上限时计数保持准确。
// 返回 true 后调用方必须配对调用 Release; 返回 false 表示已达到当前上限。
func (l *keyConcurrencyLimiter) TryAcquire(keyID, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if limit > 0 && l.active[keyID] >= limit {
		return false
	}
	l.active[keyID]++
	return true
}

// Release 归还一个在途名额; 计数归零时删除条目, 并唤醒所有等待槽释放的请求。
func (l *keyConcurrencyLimiter) Release(keyID int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	count := l.active[keyID]
	if count <= 0 {
		// 防御未配对释放导致的负数计数; 正常路径不会进入。
		return
	}
	if count == 1 {
		delete(l.active, keyID)
	} else {
		l.active[keyID] = count - 1
	}
	l.broadcastLocked()
}

// NotifyChan 返回下一次槽释放时会被关闭的广播通道快照。
// 调用方应在尝试选路前取得快照, 选路发现并发已满后等待该通道,
// 这样即使释放发生在选路与等待之间, 等待也会立即返回而不会丢失唤醒。
func (l *keyConcurrencyLimiter) NotifyChan() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.wake
}

// Wait 等待任意凭据槽释放或上下文结束; 返回 nil 表示收到释放通知, 应重新选路。
// 当前没有任何在途请求时立即返回, 避免释放恰好发生在尝试失败与 Wait 之间导致永久等待。
func (l *keyConcurrencyLimiter) Wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	if len(l.active) == 0 {
		l.mu.Unlock()
		return nil
	}
	wake := l.wake
	l.mu.Unlock()
	return l.WaitChan(ctx, wake)
}

// WaitChan 使用预先取得的唤醒通道快照等待槽释放或上下文结束。
func (l *keyConcurrencyLimiter) WaitChan(ctx context.Context, wake <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wake:
		return nil
	}
}

// Active 返回指定凭据当前在途请求数, 供测试与诊断使用。
func (l *keyConcurrencyLimiter) Active(keyID int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[keyID]
}

// trackedKeys 返回当前仍有在途计数的凭据数量, 供测试确认计数条目没有泄漏。
func (l *keyConcurrencyLimiter) trackedKeys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.active)
}

// reset 清空全部计数并唤醒等待者, 仅用于测试隔离。
func (l *keyConcurrencyLimiter) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active = make(map[int]int)
	l.broadcastLocked()
}

// broadcastLocked 关闭当前代广播通道并创建下一代; 调用方必须持有锁。
func (l *keyConcurrencyLimiter) broadcastLocked() {
	close(l.wake)
	l.wake = make(chan struct{})
}

// keyConcurrency 是进程内共享的凭据并发限制器; 转发与图片处理器共用同一份在途计数。
var keyConcurrency = newKeyConcurrencyLimiter()

// keyConcurrencySlot 是一次成功预占的凭据并发槽; Release 幂等, 支持重复调用与 panic 兜底释放。
type keyConcurrencySlot struct {
	keyID    int  // 预占的凭据 ID。
	released bool // 是否已经归还, 防止重复释放导致其他在途请求的计数被误减。
}

// Release 归还并发槽; nil 接收者与重复调用均为安全空操作。
func (s *keyConcurrencySlot) Release() {
	if s == nil || s.released {
		return
	}
	s.released = true
	keyConcurrency.Release(s.keyID)
}

// acquireKeyConcurrencySlot 按凭据当前上限尝试预占并发槽; 上限已满时返回 nil。
func acquireKeyConcurrencySlot(keyID, limit int) *keyConcurrencySlot {
	if !keyConcurrency.TryAcquire(keyID, limit) {
		return nil
	}
	return &keyConcurrencySlot{keyID: keyID}
}

// keyCapacityTarget 描述运行期叶子成员对应凭据的并发配置。
type keyCapacityTarget struct {
	keyID int // 渠道凭据主键。
	limit int // 凭据最大在途并发数; 0 表示不限制。
}

// resolveKeyCapacityTargets 为运行期分组的叶子成员预解析凭据并发配置。
// 授权暂不可用的成员不进入表, 选路时仍交由原有校验与失败路径处理, 不会被误判为并发已满。
func resolveKeyCapacityTargets(items []model.GroupItem) map[int]keyCapacityTarget {
	targets := make(map[int]keyCapacityTarget, len(items))
	for _, item := range items {
		grant, err := op.ChannelGrantGet(item.ChannelGrantID)
		if err != nil || grant.ChannelKey == nil {
			continue
		}
		targets[item.ID] = keyCapacityTarget{
			keyID: grant.ChannelKey.ID,
			limit: grant.ChannelKey.MaxConcurrency,
		}
	}
	return targets
}

// itemCapacityAcquirer 在选路锁内为候选成员尝试原子预占凭据并发槽。
// 返回 (slot, false) 表示可以选中该成员; slot 可能为 nil(成员未解析到凭据, 由后续校验处理);
// 返回 (nil, true) 表示该成员凭据已达当前并发上限, 本次跳过且不视为上游失败。
type itemCapacityAcquirer func(item model.GroupItem) (*keyConcurrencySlot, bool)

// newItemCapacityAcquirer 基于预解析的并发配置构造成员级预占函数。
func newItemCapacityAcquirer(targets map[int]keyCapacityTarget) itemCapacityAcquirer {
	return func(item model.GroupItem) (*keyConcurrencySlot, bool) {
		target, ok := targets[item.ID]
		if !ok {
			return nil, false
		}
		slot := acquireKeyConcurrencySlot(target.keyID, target.limit)
		if slot == nil {
			return nil, true
		}
		return slot, false
	}
}
