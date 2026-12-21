package rhttp

import (
	"container/list"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

const customProxyPoolCapacity = 128 // 按完整 proxyURL 隔离缓存的 Transport 上限，超出时按 LRU 淘汰并关闭空闲连接。

type cachedProxyEntry struct {
	proxyURL string
	host     string
	port     int
	client   *http.Client
	elem     *list.Element
}

var (
	directClient   *http.Client // directClient 不经代理的共享客户端。
	proxyClient    *http.Client // proxyClient 按应用设置代理地址构建的共享客户端。
	proxyClientURL string       // proxyClientURL proxyClient 当前所用的代理地址, 设置变更时据此重建。
	clientLock     sync.RWMutex
	proxyURLGetter func() (string, error) // proxyURLGetter 由上层包注入, 读取设置表中的代理地址; 用于避免 rhttp 反向依赖 op 形成导入环。

	poolLock  sync.Mutex
	poolMap   = make(map[string]*cachedProxyEntry)
	poolOrder = list.New()
)

// SetProxyURLGetter 注入应用代理地址的读取入口; 必须由持有设置缓存的上层包在初始化时调用一次。
func SetProxyURLGetter(getter func() (string, error)) {
	clientLock.Lock()
	defer clientLock.Unlock()
	proxyURLGetter = getter
}

// New 返回按指定代理地址新建的独占客户端, 不进入连接池。
// 调用方用完必须 CloseIdleConnections; 适用于草稿探测等一次性地址。
func New(proxyURL string) (*http.Client, error) {
	if proxyURL == "" {
		return nil, fmt.Errorf("proxy url is empty")
	}
	return newCustomProxyClient(proxyURL)
}

// GetPooled 按完整 proxyURL 返回受 LRU 管理的共享代理客户端（含认证凭据隔离，同渠道不同 Key 不会串连接池）。
// 仅在 sing-box 重启/换端口或 LRU 淘汰时关闭空闲连接；http.Client.Timeout 恒为 0 以保障 SSE 长连接与慢首字模型。
func GetPooled(proxyURL string) (*http.Client, error) {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return nil, fmt.Errorf("proxy url is empty")
	}

	poolLock.Lock()
	if entry, ok := poolMap[trimmed]; ok {
		poolOrder.MoveToFront(entry.elem)
		client := entry.client
		poolLock.Unlock()
		return client, nil
	}
	poolLock.Unlock()

	client, host, port, err := newCustomProxyClientWithMeta(trimmed)
	if err != nil {
		return nil, err
	}

	var evicted *http.Client
	poolLock.Lock()
	if existing, ok := poolMap[trimmed]; ok {
		poolOrder.MoveToFront(existing.elem)
		poolLock.Unlock()
		client.CloseIdleConnections()
		return existing.client, nil
	}
	entry := &cachedProxyEntry{
		proxyURL: trimmed,
		host:     host,
		port:     port,
		client:   client,
	}
	entry.elem = poolOrder.PushFront(entry)
	poolMap[trimmed] = entry

	if poolOrder.Len() > customProxyPoolCapacity {
		oldestElem := poolOrder.Back()
		if oldestElem != nil {
			oldest := oldestElem.Value.(*cachedProxyEntry)
			poolOrder.Remove(oldestElem)
			delete(poolMap, oldest.proxyURL)
			evicted = oldest.client
		}
	}
	poolLock.Unlock()

	if evicted != nil {
		evicted.CloseIdleConnections()
	}
	return client, nil
}

// ResetLocalProxyPort 清理缓存中所有指向本机(127.0.0.1/localhost)指定端口的代理客户端并关闭其空闲连接。
// 当 sing-box 发生重启、换端口或轮换内部认证密钥后调用，防止复用失效 TCP 连接导致 POST 报 EOF。
func ResetLocalProxyPort(port int) {
	var toClose []*http.Client

	poolLock.Lock()
	for key, entry := range poolMap {
		if !isLoopbackHost(entry.host) {
			continue
		}
		if port > 0 && entry.port != port {
			continue
		}
		poolOrder.Remove(entry.elem)
		delete(poolMap, key)
		toClose = append(toClose, entry.client)
	}
	poolLock.Unlock()

	for _, c := range toClose {
		c.CloseIdleConnections()
	}
}

func isLoopbackHost(host string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	return lower == "127.0.0.1" || lower == "localhost" || lower == "::1"
}

// Proxy 返回按应用设置(setting key: proxy_url)代理地址构建的共享客户端。
// 设置未填代理地址时报错而不静默直连: 调用方要的就是走代理, 直连需求由 Direct 表达。
func Proxy() (*http.Client, error) {
	clientLock.RLock()
	getter := proxyURLGetter
	clientLock.RUnlock()
	if getter == nil {
		return nil, fmt.Errorf("proxy url getter is not configured")
	}
	currentProxyURL, err := getter()
	if err != nil {
		return nil, err
	}
	if currentProxyURL == "" {
		return nil, fmt.Errorf("proxy url is empty")
	}

	clientLock.RLock()
	if proxyClient != nil && proxyClientURL == currentProxyURL {
		clientLock.RUnlock()
		return proxyClient, nil
	}
	clientLock.RUnlock()

	clientLock.Lock()
	defer clientLock.Unlock()

	// 取写锁期间设置可能已被其他协程重建, 故再核对一次地址。
	if proxyClient != nil && proxyClientURL == currentProxyURL {
		return proxyClient, nil
	}

	client, err := newCustomProxyClient(currentProxyURL)
	if err != nil {
		return nil, err
	}
	// 代理地址变更后旧客户端不再被引用, 关掉空闲连接免得连接池残留。
	if proxyClient != nil {
		proxyClient.CloseIdleConnections()
	}
	proxyClient = client
	proxyClientURL = currentProxyURL
	return proxyClient, nil
}

// Direct 返回不经任何代理的共享客户端。
func Direct() (*http.Client, error) {
	clientLock.RLock()
	if directClient != nil {
		clientLock.RUnlock()
		return directClient, nil
	}
	clientLock.RUnlock()

	clientLock.Lock()
	defer clientLock.Unlock()

	if directClient != nil {
		return directClient, nil
	}
	cloned, err := clonedDefaultTransport()
	if err != nil {
		return nil, err
	}
	// 克隆自 http.DefaultTransport 会带上 ProxyFromEnvironment, 直连须显式清掉。
	cloned.Proxy = nil
	directClient = &http.Client{Transport: cloned}
	return directClient, nil
}

func clonedDefaultTransport() (*http.Transport, error) {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("default transport is not *http.Transport")
	}
	cloned := transport.Clone()
	// 保持 ResponseHeaderTimeout = 0（由请求 ctx 及路由策略首字超时精确控制），防止慢首字思考模型被误杀。
	cloned.ResponseHeaderTimeout = 0
	return cloned, nil
}

func newCustomProxyClient(proxyURLStr string) (*http.Client, error) {
	client, _, _, err := newCustomProxyClientWithMeta(proxyURLStr)
	return client, err
}

func newCustomProxyClientWithMeta(proxyURLStr string) (*http.Client, string, int, error) {
	cloned, err := clonedDefaultTransport()
	if err != nil {
		return nil, "", 0, err
	}

	proxyURL, err := url.Parse(proxyURLStr)
	if err != nil {
		return nil, "", 0, fmt.Errorf("invalid proxy url: %w", err)
	}

	host := proxyURL.Hostname()
	port, _ := strconv.Atoi(proxyURL.Port())

	switch proxyURL.Scheme {
	case "http", "https":
		cloned.Proxy = http.ProxyURL(proxyURL)
	case "socks5", "socks5h":
		// forward 必须显式给出带 Timeout 的 Dialer: proxy.Direct 用的是零值 net.Dialer, 拨到 SOCKS 服务器这一跳没有超时,
		// 而替换 DialContext 又会覆盖掉 DefaultTransport 自带的 30s 拨号超时。
		socksDialer, err := proxy.FromURL(proxyURL, &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second})
		if err != nil {
			return nil, "", 0, fmt.Errorf("invalid socks proxy: %w", err)
		}
		// SOCKS 握手要走 ctx 才能被上层的超时和取消打断; Dialer.Dial 内部把 ctx 写死成 Background 且已被标记弃用。
		contextDialer, ok := socksDialer.(proxy.ContextDialer)
		if !ok {
			return nil, "", 0, fmt.Errorf("socks proxy dialer does not support context")
		}
		// SOCKS 代理无法通过 Transport.Proxy 表达, 只能改拨号入口。
		cloned.Proxy = nil
		cloned.DialContext = contextDialer.DialContext
	default:
		return nil, "", 0, fmt.Errorf("unsupported proxy scheme: %s", proxyURL.Scheme)
	}

	// Timeout 恒为 0：SSE 流式传输不限响应体总时长，完全交由上层 request.Context() 与首字/空闲超时控制。
	return &http.Client{Transport: cloned, Timeout: 0}, host, port, nil
}
