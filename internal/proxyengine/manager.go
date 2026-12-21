package proxyengine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errReloadUnsupported = errors.New("sighup reload unsupported on this platform")

const (
	maxRecentLogLines     = 50
	readyWaitTimeout      = 5 * time.Second
	reloadSettleDuration  = 350 * time.Millisecond
	stopGraceTimeout      = 3 * time.Second
	checkConfigTimeout    = 10 * time.Second
	supervisorStableReset = 60 * time.Second
)

// EngineStatus 描述 sing-box 单端口分流引擎的实时运行状态。
type EngineStatus struct {
	Enabled         bool       `json:"enabled"`
	Running         bool       `json:"running"`
	BinaryPath      string     `json:"binary_path"`
	BinaryFound     bool       `json:"binary_found"`
	Version         string     `json:"version"`
	PID             int        `json:"pid"`
	ListenAddr      string     `json:"listen_addr"`
	ListenPort      int        `json:"listen_port"`
	ConfigHash      string     `json:"config_hash"`
	ActiveNodeCount int        `json:"active_node_count"`
	GroupCount      int        `json:"group_count"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	LastReloadAt    *time.Time `json:"last_reload_at,omitempty"`
	LastReloadMode  string     `json:"last_reload_mode,omitempty"` // unchanged | sighup | restart | stopped
	RestartCount    int        `json:"restart_count"`
	LastError       string     `json:"last_error,omitempty"`
	RecentLogs      []string   `json:"recent_logs"`
}

// ApplyResult 描述一次配置应用的结果。
type ApplyResult struct {
	Action string // unchanged | sighup | restart | stopped
	Hash   string
	Groups []ProxyGroup
}

// Manager 负责 sing-box 配置预检、子进程托管、SIGHUP 热重载、平滑重启与异常自动拉起。
type Manager struct {
	mu sync.Mutex

	dataDir          string
	onTransportReset func(listenPort int)

	enabled         bool
	binaryPath      string
	version         string
	legacyDNS       bool
	listenPort      int
	authPassword    string
	configPath      string
	configHash      string
	activeNodeCount int
	groups          []ProxyGroup
	activeUsers     map[string]struct{}

	cmd        *exec.Cmd
	waitDone   chan struct{}
	stopping   bool
	running    bool
	pid        int
	startedAt  *time.Time
	lastReload *time.Time
	reloadMode string
	restarts   int
	lastError  string
	recentLogs []string

	// 供单元测试替换外部二进制校验/启动流程。
	checkHook func(ctx context.Context, binary, cfgPath string) error
}

// NewManager 创建 sing-box 进程托管器。dataDir 为配置与临时文件根目录（如 ./data）。
func NewManager(dataDir string, onTransportReset func(listenPort int)) *Manager {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "./data"
	}
	return &Manager{
		dataDir:          dataDir,
		onTransportReset: onTransportReset,
		activeUsers:      make(map[string]struct{}),
		recentLogs:       make([]string, 0, maxRecentLogLines),
	}
}

// ResolveBinary 查找可用的 sing-box 二进制路径: 显式配置路径 -> <dataDir>/bin/sing-box -> PATH。
func (m *Manager) ResolveBinary(configured string) (string, bool) {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		if st, err := os.Stat(trimmed); err == nil && !st.IsDir() {
			return trimmed, true
		}
	}
	binName := "sing-box"
	if runtime.GOOS == "windows" {
		binName = "sing-box.exe"
	}
	localCandidate := filepath.Join(m.dataDir, "bin", binName)
	if st, err := os.Stat(localCandidate); err == nil && !st.IsDir() {
		return localCandidate, true
	}
	if found, err := exec.LookPath("sing-box"); err == nil && found != "" {
		return found, true
	}
	return "", false
}

var singboxVersionRegex = regexp.MustCompile(`sing-box version\s+([0-9]+)\.([0-9]+)(?:\.([0-9A-Za-z._-]+))?`)

// ProbeBinaryVersion 查询 sing-box 版本号并判断是否需要使用 1.11 兼容 DNS 字段。
func ProbeBinaryVersion(ctx context.Context, binary string) (version string, legacyDNS bool, err error) {
	if strings.TrimSpace(binary) == "" {
		return "", false, errors.New("binary path is empty")
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, binary, "version").CombinedOutput()
	if err != nil {
		return "", false, fmt.Errorf("probe sing-box version: %w", err)
	}
	text := string(out)
	matches := singboxVersionRegex.FindStringSubmatch(text)
	if len(matches) < 3 {
		line := strings.TrimSpace(strings.Split(text, "\n")[0])
		return line, false, nil
	}
	major, _ := strconv.Atoi(matches[1])
	minor, _ := strconv.Atoi(matches[2])
	ver := matches[1] + "." + matches[2]
	if matches[3] != "" {
		ver += "." + matches[3]
	}
	return ver, major == 1 && minor < 12, nil
}

// ApplyConfig 校验并应用最新 sing-box 配置：
//   - enabled=false 时优雅停止子进程；
//   - 配置 Hash 与端口、二进制均未变化时跳过重载（满足「仅节点名/流量变化免重载」）；
//   - 写入临时文件并先执行 `sing-box check`，校验失败保留旧进程不中断服务；
//   - 端口未变时优先尝试 SIGHUP 热重载，不支持或退出则平滑重启并回调清理旧端口空闲连接池。
func (m *Manager) ApplyConfig(ctx context.Context, enabled bool, configuredBinary string, opts ConfigOptions) (*ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.enabled = enabled
	m.listenPort = opts.ListenPort
	m.authPassword = opts.AuthPassword

	if !enabled {
		m.stopLocked()
		now := time.Now()
		m.lastReload = &now
		m.reloadMode = "stopped"
		m.activeUsers = make(map[string]struct{})
		m.groups = nil
		m.activeNodeCount = 0
		return &ApplyResult{Action: "stopped"}, nil
	}

	binary, found := m.ResolveBinary(configuredBinary)
	if !found {
		err := errors.New("sing-box binary not found (checked configured path, data/bin/sing-box, and PATH)")
		m.lastError = err.Error()
		return nil, err
	}

	ver, legacyDNS, verErr := ProbeBinaryVersion(ctx, binary)
	if verErr == nil {
		m.version = ver
		m.legacyDNS = legacyDNS
	}
	opts.LegacyDNS = m.legacyDNS

	gen, err := GenerateSingboxConfig(opts)
	if err != nil {
		m.lastError = m.redactLocked(err.Error())
		return nil, err
	}

	// 0 个活跃节点时进入待机态：优雅停掉子进程，不空转占内存也不触发空 outbounds 报错。
	if gen.ActiveNodeCount == 0 {
		m.stopLocked()
		now := time.Now()
		m.binaryPath = binary
		m.configHash = ""
		m.activeNodeCount = 0
		m.groups = nil
		m.activeUsers = make(map[string]struct{})
		m.lastReload = &now
		m.reloadMode = "standby"
		m.lastError = ""
		return &ApplyResult{Action: "standby"}, nil
	}

	// 若已在运行且配置 Hash、端口与二进制均无变化，则跳过重载，仅更新内存中的组元数据（如展示名）。
	if m.running && m.configHash == gen.Hash && m.binaryPath == binary && m.listenPort == opts.ListenPort {
		m.groups = gen.Groups
		m.activeNodeCount = gen.ActiveNodeCount
		m.activeUsers = gen.ActiveUsers
		m.reloadMode = "unchanged"
		return &ApplyResult{
			Action: "unchanged",
			Hash:   gen.Hash,
			Groups: gen.Groups,
		}, nil
	}

	cfgDir := filepath.Join(m.dataDir, "singbox")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		m.lastError = err.Error()
		return nil, fmt.Errorf("create singbox dir: %w", err)
	}
	tmpPath := filepath.Join(cfgDir, "config.tmp.json")
	finalPath := filepath.Join(cfgDir, "config.json")
	if err := os.WriteFile(tmpPath, gen.JSON, 0o600); err != nil {
		m.lastError = err.Error()
		return nil, fmt.Errorf("write temp singbox config: %w", err)
	}
	defer func() { _ = os.Remove(tmpPath) }()

	if err := m.runCheckLocked(ctx, binary, tmpPath); err != nil {
		redacted := m.redactLocked(err.Error())
		m.lastError = redacted
		return nil, errors.New(redacted)
	}

	if err := os.Rename(tmpPath, finalPath); err != nil {
		m.lastError = err.Error()
		return nil, fmt.Errorf("commit singbox config: %w", err)
	}

	prevPort := m.listenPort
	sameRuntime := m.running && m.binaryPath == binary && prevPort == opts.ListenPort && m.configPath == finalPath

	m.binaryPath = binary
	m.configPath = finalPath
	m.configHash = gen.Hash
	m.activeNodeCount = gen.ActiveNodeCount
	m.groups = gen.Groups
	m.activeUsers = gen.ActiveUsers

	action := "restart"
	if sameRuntime && m.cmd != nil {
		if reloadErr := signalReload(m.cmd); reloadErr == nil {
			// 等待极短窗口确认进程在 SIGHUP 后未退出且端口仍可连。
			if m.verifyAliveAfterReloadLocked(opts.ListenPort) {
				action = "sighup"
			}
		}
	}

	var resetPorts []int
	if action == "restart" {
		m.stopLocked()
		if err := m.startProcessLocked(); err != nil {
			m.lastError = m.redactLocked(err.Error())
			return nil, err
		}
		if err := waitTCPReady(fmt.Sprintf("127.0.0.1:%d", opts.ListenPort), readyWaitTimeout); err != nil {
			m.stopLocked()
			m.lastError = fmt.Sprintf("sing-box did not become ready on 127.0.0.1:%d: %v", opts.ListenPort, err)
			return nil, errors.New(m.lastError)
		}
		if prevPort > 0 && prevPort != opts.ListenPort {
			resetPorts = append(resetPorts, prevPort)
		}
		resetPorts = append(resetPorts, opts.ListenPort)
	}

	now := time.Now()
	m.lastReload = &now
	m.reloadMode = action
	m.lastError = ""
	resetHook := m.onTransportReset
	res := &ApplyResult{
		Action: action,
		Hash:   gen.Hash,
		Groups: gen.Groups,
	}
	// 释放锁后再触发连接池清理，避免与 rhttp 锁产生潜在死锁。
	if resetHook != nil && len(resetPorts) > 0 {
		m.mu.Unlock()
		for _, p := range resetPorts {
			resetHook(p)
		}
		m.mu.Lock()
	}
	return res, nil
}

// Restart 强制平滑重启当前 sing-box 进程（保留现有配置）。
func (m *Manager) Restart(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.enabled || m.binaryPath == "" || m.configPath == "" {
		return errors.New("sing-box engine is not enabled or configured")
	}
	if err := m.runCheckLocked(ctx, m.binaryPath, m.configPath); err != nil {
		m.lastError = m.redactLocked(err.Error())
		return errors.New(m.lastError)
	}
	m.stopLocked()
	if err := m.startProcessLocked(); err != nil {
		m.lastError = m.redactLocked(err.Error())
		return err
	}
	if err := waitTCPReady(fmt.Sprintf("127.0.0.1:%d", m.listenPort), readyWaitTimeout); err != nil {
		m.stopLocked()
		m.lastError = fmt.Sprintf("sing-box restart ready timeout: %v", err)
		return errors.New(m.lastError)
	}
	now := time.Now()
	m.lastReload = &now
	m.reloadMode = "restart"
	m.lastError = ""
	resetHook := m.onTransportReset
	port := m.listenPort
	if resetHook != nil && port > 0 {
		m.mu.Unlock()
		resetHook(port)
		m.mu.Lock()
	}
	return nil
}

// Stop 优雅停止 sing-box 子进程，供主程序退出回调使用。
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = false
	m.stopLocked()
	return nil
}

// Status 返回当前引擎状态快照（已脱敏，不含内部密码）。
func (m *Manager) Status(configuredBinary string) EngineStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	bin := m.binaryPath
	found := bin != ""
	if !found {
		bin, found = m.ResolveBinary(configuredBinary)
	}
	logsCopy := make([]string, len(m.recentLogs))
	copy(logsCopy, m.recentLogs)

	listenAddr := ""
	if m.listenPort > 0 {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", m.listenPort)
	}

	return EngineStatus{
		Enabled:         m.enabled,
		Running:         m.running,
		BinaryPath:      bin,
		BinaryFound:     found,
		Version:         m.version,
		PID:             m.pid,
		ListenAddr:      listenAddr,
		ListenPort:      m.listenPort,
		ConfigHash:      m.configHash,
		ActiveNodeCount: m.activeNodeCount,
		GroupCount:      len(m.groups),
		StartedAt:       m.startedAt,
		LastReloadAt:    m.lastReload,
		LastReloadMode:  m.reloadMode,
		RestartCount:    m.restarts,
		LastError:       m.lastError,
		RecentLogs:      logsCopy,
	}
}

// SnapshotRuntime 返回路由解析器所需的运行态快照。
type RuntimeSnapshot struct {
	Enabled      bool
	Running      bool
	ListenPort   int
	AuthPassword string
	ActiveUsers  map[string]struct{}
	Groups       []ProxyGroup
}

func (m *Manager) SnapshotRuntime() RuntimeSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()

	users := make(map[string]struct{}, len(m.activeUsers))
	for k := range m.activeUsers {
		users[k] = struct{}{}
	}
	groups := make([]ProxyGroup, len(m.groups))
	copy(groups, m.groups)

	return RuntimeSnapshot{
		Enabled:      m.enabled,
		Running:      m.running,
		ListenPort:   m.listenPort,
		AuthPassword: m.authPassword,
		ActiveUsers:  users,
		Groups:       groups,
	}
}

func (m *Manager) runCheckLocked(ctx context.Context, binary, cfgPath string) error {
	if m.checkHook != nil {
		return m.checkHook(ctx, binary, cfgPath)
	}
	checkCtx, cancel := context.WithTimeout(ctx, checkConfigTimeout)
	defer cancel()
	out, err := exec.CommandContext(checkCtx, binary, "check", "-c", cfgPath).CombinedOutput()
	if err != nil {
		snippet := strings.TrimSpace(string(out))
		if snippet != "" {
			return fmt.Errorf("sing-box check failed: %s", snippet)
		}
		return fmt.Errorf("sing-box check failed: %w", err)
	}
	return nil
}

func (m *Manager) verifyAliveAfterReloadLocked(port int) bool {
	waitDone := m.waitDone
	m.mu.Unlock()
	defer m.mu.Lock()

	select {
	case <-waitDone:
		return false
	case <-time.After(reloadSettleDuration):
	}
	return waitTCPReady(fmt.Sprintf("127.0.0.1:%d", port), 1500*time.Millisecond) == nil
}

type startedProcess struct {
	cmd      *exec.Cmd
	waitDone chan struct{}
	err      error
}

// startProcessLocked 在独立且绑定 OS 线程 (runtime.LockOSThread) 的 goroutine 中启动并等待 sing-box。
// Linux 下 Pdeathsig 绑定在发起 fork 的 OS 线程上；锁定线程直至 cmd.Wait 返回可杜绝 Go 调度回收线程误杀子进程。
func (m *Manager) startProcessLocked() error {
	binary := m.binaryPath
	cfgPath := m.configPath
	startedCh := make(chan startedProcess, 1)
	startedAt := time.Now()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		cmd := exec.Command(binary, "run", "-c", cfgPath)
		configureSubprocess(cmd)

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			startedCh <- startedProcess{err: fmt.Errorf("sing-box stdout pipe: %w", err)}
			return
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			startedCh <- startedProcess{err: fmt.Errorf("sing-box stderr pipe: %w", err)}
			return
		}
		if err := cmd.Start(); err != nil {
			startedCh <- startedProcess{err: fmt.Errorf("start sing-box: %w", err)}
			return
		}

		waitDone := make(chan struct{})
		startedCh <- startedProcess{cmd: cmd, waitDone: waitDone}

		go m.captureStream(stdout)
		go m.captureStream(stderr)

		waitErr := cmd.Wait()
		close(waitDone)
		m.handleProcessExit(cmd, startedAt, waitErr)
	}()

	started := <-startedCh
	if started.err != nil {
		return started.err
	}

	m.cmd = started.cmd
	m.waitDone = started.waitDone
	m.stopping = false
	m.running = true
	m.pid = started.cmd.Process.Pid
	m.startedAt = &startedAt
	return nil
}

func (m *Manager) stopLocked() {
	if m.cmd == nil {
		m.running = false
		m.pid = 0
		return
	}
	cmd := m.cmd
	waitDone := m.waitDone
	m.stopping = true
	m.cmd = nil
	m.waitDone = nil
	m.running = false
	m.pid = 0

	m.mu.Unlock()
	terminateSubprocess(cmd, waitDone, stopGraceTimeout)
	m.mu.Lock()
}

func (m *Manager) handleProcessExit(cmd *exec.Cmd, started time.Time, waitErr error) {
	m.mu.Lock()
	// 若已经不是当前活跃进程，或属于主动停止，则不再拉起。
	if m.cmd != cmd || m.stopping || !m.enabled {
		m.mu.Unlock()
		return
	}
	m.running = false
	m.pid = 0
	m.cmd = nil
	m.waitDone = nil
	if waitErr != nil {
		m.lastError = m.redactLocked(fmt.Sprintf("sing-box exited unexpectedly: %v", waitErr))
	} else {
		m.lastError = "sing-box exited unexpectedly"
	}

	if time.Since(started) >= supervisorStableReset {
		m.restarts = 0
	}
	m.restarts++
	backoff := supervisorBackoff(m.restarts)
	port := m.listenPort
	m.mu.Unlock()

	time.Sleep(backoff)

	m.mu.Lock()
	if !m.enabled || m.stopping || m.running || m.binaryPath == "" || m.configPath == "" {
		m.mu.Unlock()
		return
	}
	if err := m.startProcessLocked(); err != nil {
		m.lastError = m.redactLocked(fmt.Sprintf("sing-box auto-restart failed: %v", err))
		m.mu.Unlock()
		return
	}
	resetHook := m.onTransportReset
	m.mu.Unlock()

	if waitTCPReady(fmt.Sprintf("127.0.0.1:%d", port), readyWaitTimeout) == nil && resetHook != nil {
		resetHook(port)
	}
}

func supervisorBackoff(attempt int) time.Duration {
	switch {
	case attempt <= 1:
		return 1 * time.Second
	case attempt == 2:
		return 2 * time.Second
	case attempt == 3:
		return 5 * time.Second
	default:
		return 15 * time.Second
	}
}

func (m *Manager) captureStream(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), 128*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		m.mu.Lock()
		redacted := m.redactLocked(line)
		if len(m.recentLogs) >= maxRecentLogLines {
			copy(m.recentLogs, m.recentLogs[1:])
			m.recentLogs[maxRecentLogLines-1] = redacted
		} else {
			m.recentLogs = append(m.recentLogs, redacted)
		}
		m.mu.Unlock()
	}
}

func (m *Manager) redactLocked(text string) string {
	if m.authPassword != "" && strings.Contains(text, m.authPassword) {
		text = strings.ReplaceAll(text, m.authPassword, "[REDACTED]")
	}
	return text
}

func waitTCPReady(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		lastErr = err
		time.Sleep(100 * time.Millisecond)
	}
	if lastErr == nil {
		lastErr = errors.New("tcp ready timeout")
	}
	return lastErr
}
