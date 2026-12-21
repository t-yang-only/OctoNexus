package proxyengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	nodeTestTimeout            = 10 * time.Second
	nodeTestMaxConcurrency     = 4
	nodeTestMaxBodyBytes       = 8 * 1024
)

var nodeTestSem = make(chan struct{}, nodeTestMaxConcurrency)

// ExitProbeEndpoint 定义单个出口 IP 探测端点及其响应解析器。
type ExitProbeEndpoint struct {
	Name  string
	URL   string
	Parse func(body []byte) (string, error)
}

// DefaultExitProbeEndpoints 按优先级提供主备出口 IP 探测服务，主站不可达时自动回退。
var DefaultExitProbeEndpoints = []ExitProbeEndpoint{
	{
		Name: "ipify",
		URL:  "https://api.ipify.org?format=json",
		Parse: func(body []byte) (string, error) {
			var payload struct {
				IP string `json:"ip"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				return "", err
			}
			return validateIPString(payload.IP)
		},
	},
	{
		Name: "cloudflare-trace",
		URL:  "https://1.1.1.1/cdn-cgi/trace",
		Parse: func(body []byte) (string, error) {
			for _, line := range strings.Split(string(body), "\n") {
				if strings.HasPrefix(line, "ip=") {
					return validateIPString(strings.TrimPrefix(line, "ip="))
				}
			}
			return "", errors.New("ip field not found in cloudflare trace")
		},
	},
	{
		Name: "ifconfig",
		URL:  "https://ifconfig.me/ip",
		Parse: func(body []byte) (string, error) {
			return validateIPString(string(body))
		},
	},
}

// NodeTestResult 描述单次经由 sing-box 单端口分流出口的连通性与出口 IP 实测结果。
type NodeTestResult struct {
	OK        bool   `json:"ok"`
	AuthUser  string `json:"auth_user"`
	ExitIP    string `json:"exit_ip,omitempty"`
	LatencyMS int    `json:"latency_ms"`
	Endpoint  string `json:"endpoint,omitempty"`
	Error     string `json:"error,omitempty"`
}

// TestExitThroughSinglePort 经由本机 sing-box 单端口 + authUser 探测真实出口 IP 与延迟。
// 强制短超时(10s)与并发上限(4)，并支持多探针回退；所有错误信息自动脱敏密码。
func TestExitThroughSinglePort(
	ctx context.Context,
	listenPort int,
	authUser string,
	authPassword string,
	endpoints ...ExitProbeEndpoint,
) NodeTestResult {
	res := NodeTestResult{AuthUser: authUser, LatencyMS: -1}
	if listenPort <= 0 || strings.TrimSpace(authUser) == "" || strings.TrimSpace(authPassword) == "" {
		res.Error = "invalid sing-box test parameters"
		return res
	}

	if len(endpoints) == 0 {
		endpoints = DefaultExitProbeEndpoints
	}

	// 受控并发信号量，避免前端批量点测打满节点连接。
	select {
	case nodeTestSem <- struct{}{}:
		defer func() { <-nodeTestSem }()
	case <-ctx.Done():
		res.Error = "probe canceled while waiting for concurrency slot"
		return res
	}

	proxyStr := BuildSinglePortProxyURL(listenPort, authUser, authPassword)
	parsedProxy, err := url.Parse(proxyStr)
	if err != nil {
		res.Error = "invalid proxy url"
		return res
	}

	transport := &http.Transport{
		Proxy:               http.ProxyURL(parsedProxy),
		DialContext:         (&net.Dialer{Timeout: 6 * time.Second}).DialContext,
		TLSHandshakeTimeout: 6 * time.Second,
		DisableKeepAlives:   true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport}
	probeCtx, cancel := context.WithTimeout(ctx, nodeTestTimeout)
	defer cancel()

	var lastErr string
	for _, ep := range endpoints {
		started := time.Now()
		req, reqErr := http.NewRequestWithContext(probeCtx, http.MethodGet, ep.URL, nil)
		if reqErr != nil {
			lastErr = reqErr.Error()
			continue
		}
		req.Header.Set("User-Agent", "OctoNexus-ProxyProbe/1.0")
		resp, doErr := client.Do(req)
		if doErr != nil {
			lastErr = sanitizeTestError(doErr.Error(), authPassword)
			if probeCtx.Err() != nil {
				break
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, nodeTestMaxBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if readErr != nil {
				lastErr = sanitizeTestError(readErr.Error(), authPassword)
			} else {
				lastErr = fmt.Sprintf("%s returned HTTP %d", ep.Name, resp.StatusCode)
			}
			continue
		}
		ip, parseErr := ep.Parse(body)
		if parseErr != nil {
			lastErr = fmt.Sprintf("%s parse failed: %v", ep.Name, parseErr)
			continue
		}
		res.OK = true
		res.ExitIP = ip
		res.LatencyMS = int(time.Since(started).Milliseconds())
		res.Endpoint = ep.Name
		res.Error = ""
		return res
	}

	if lastErr == "" {
		lastErr = "all exit probe endpoints failed"
	}
	res.Error = sanitizeTestError(lastErr, authPassword)
	return res
}

func validateIPString(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if ip := net.ParseIP(trimmed); ip != nil {
		return ip.String(), nil
	}
	return "", fmt.Errorf("invalid ip %q", trimmed)
}

func sanitizeTestError(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
	}
	return msg
}
