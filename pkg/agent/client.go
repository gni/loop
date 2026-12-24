package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/buildinfo"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/limits"
	"github.com/gni/loop/pkg/process"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/transport/sse"
)

type mcpTransportKind uint8

const (
	mcpTransportUnset mcpTransportKind = iota
	mcpTransportStdio
	mcpTransportSSE
	mcpTransportHTTP
)

type mcpClient struct {
	ctx               context.Context
	closeOnce         sync.Once
	processDone       chan struct{}
	dirty             atomic.Bool
	timeout           time.Duration
	resolveCredential func(context.Context) (string, error)
	name              string
	config            config.MCPServerConfig
	transport         mcpTransportKind
	sessionID         string
	protocolVersion   string
	capabilities      *mcpCapabilities
	cmd               *exec.Cmd
	stdin             io.WriteCloser
	postURL           string
	sseBody           io.ReadCloser
	requests          map[int64]chan string
	requestMu         sync.Mutex
	closed            bool
	writeMu           sync.Mutex
	nextID            int64
	initialized       bool
	client            *http.Client
	sseTransport      *http.Transport
	cancel            context.CancelFunc
	connectTimeout    time.Duration
}

type mcpCapabilities struct {
	Tools     *struct{} `json:"tools"`
	Resources *struct{} `json:"resources"`
}

type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (c *mcpClient) applyHeaders(req *http.Request, contentType string) {
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	transporthttp.ApplyProviderHeaders(req.Header, c.config.Headers)
}

func (c *mcpClient) postJSON(ctx context.Context, payload []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.postURL, bytes.NewBuffer(payload))
	if err != nil {
		return nil, transporthttp.RedactError(err)
	}
	c.applyHeaders(req, "application/json")
	if c.resolveCredential != nil {
		key, err := c.resolveCredential(ctx)
		if err != nil {
			return nil, transporthttp.RedactError(err)
		}
		if key != "" && req.Header.Get("Authorization") == "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	if c.transport == mcpTransportHTTP {
		req.Header.Set("Accept", "application/json, text/event-stream")
		c.requestMu.Lock()
		if c.sessionID != "" {
			req.Header.Set("Mcp-Session-Id", c.sessionID)
		}
		if c.protocolVersion != "" {
			req.Header.Set("MCP-Protocol-Version", c.protocolVersion)
		}
		c.requestMu.Unlock()
	}
	response, err := c.client.Do(req)
	return response, transporthttp.RedactError(err)
}

func decodeRPCResponse(raw string, resultDest any) error {
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return err
	}
	if env.Error != nil {
		return fmt.Errorf("MCP error: %s", env.Error.Message)
	}
	if len(env.Result) == 0 || string(env.Result) == "null" {
		return fmt.Errorf("MCP response missing result")
	}
	if resultDest != nil {
		return json.Unmarshal(env.Result, resultDest)
	}
	return nil
}

func (c *mcpClient) requestResult(ctx context.Context, method string, params, result any) error {
	response, err := c.requestWithTimeout(ctx, method, params, c.requestTimeout())
	if err != nil {
		return err
	}
	return transporthttp.RedactError(decodeRPCResponse(response, result))
}

func (c *mcpClient) requestTimeout() time.Duration {
	if c.timeout > 0 {
		return c.timeout
	}
	return limits.MCPRequestTimeout()
}

func (c *mcpClient) completeHandshake() error {
	if err := c.handshake(); err != nil {
		c.close()
		return fmt.Errorf("handshake failed: %w", err)
	}
	return nil
}

// A connection and all its RPCs stop when the owning agent is disposed.
func (c *mcpClient) context() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *mcpClient) start() error {
	if c.cancel == nil {
		c.ctx, c.cancel = context.WithCancel(c.context())
	}
	if strings.EqualFold(c.config.Type, "stdio") || (c.config.URL == "" && c.config.Command != "") {
		c.transport = mcpTransportStdio
		return c.startStdio()
	}
	if c.config.URL == "" {
		return fmt.Errorf("MCP server '%s' is missing 'url' or 'command' config", c.name)
	}
	if strings.EqualFold(c.config.Type, "sse") {
		c.transport = mcpTransportSSE
		return c.startSSE()
	}
	return c.startHTTP()
}

func (c *mcpClient) startSSE() error {
	ctx, cancel := c.context(), c.cancel

	req, err := http.NewRequestWithContext(ctx, "GET", c.config.URL, nil)
	if err != nil {
		cancel()
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	c.applyHeaders(req, "")
	if c.resolveCredential != nil {
		key, err := c.resolveCredential(ctx)
		if err != nil {
			cancel()
			return err
		}
		if key != "" && req.Header.Get("Authorization") == "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}

	var sseTransport *http.Transport
	if transport, ok := c.client.Transport.(*http.Transport); ok && transport != nil {
		sseTransport = transport.Clone()
		sseTransport.ResponseHeaderTimeout = c.connectTimeout
		sseTransport.TLSHandshakeTimeout = c.connectTimeout
	} else {
		sseTransport = &http.Transport{
			ResponseHeaderTimeout: c.connectTimeout,
			TLSHandshakeTimeout:   c.connectTimeout,
		}
	}
	sseClient := *c.client
	sseClient.Timeout = 0
	sseClient.Transport = sseTransport

	c.requestMu.Lock()
	c.sseTransport = sseTransport
	c.requestMu.Unlock()

	resp, err := sseClient.Do(req)
	if err != nil {
		sseTransport.CloseIdleConnections()
		cancel()
		return err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		sseTransport.CloseIdleConnections()
		cancel()
		return fmt.Errorf("HTTP error %d", resp.StatusCode)
	}

	body := resp.Body
	c.requestMu.Lock()
	if c.closed {
		c.requestMu.Unlock()
		_ = body.Close()
		sseTransport.CloseIdleConnections()
		cancel()
		return fmt.Errorf("MCP server '%s' connection closed during startup", c.name)
	}
	c.sseBody = body
	c.requestMu.Unlock()
	endpointChan := make(chan string, 1)

	go func() {
		defer body.Close()
		defer c.failPendingRequests()
		defer close(endpointChan)
		reader := sse.NewReader(body)
		for {
			event, err := reader.Read(ctx)
			if err != nil {
				if err != io.EOF {
					mcpLog("SSE connection error for '%s': %v\n", c.name, err)
				}
				return
			}
			if event.Name == "endpoint" {
				postURL := c.resolveEndpointURL(event.Data)
				select {
				case endpointChan <- postURL:
				default:
				}
			} else {
				c.handleMessage(event.Data)
			}
		}
	}()

	connectTimer := time.NewTimer(c.connectTimeout)
	defer connectTimer.Stop()
	select {
	case postURL, ok := <-endpointChan:
		if !ok {
			c.close()
			return fmt.Errorf("MCP server '%s' closed its SSE stream before providing an endpoint", c.name)
		}
		if postURL == "" {
			c.close()
			return fmt.Errorf("MCP server '%s' supplied an invalid or cross-origin endpoint", c.name)
		}
		c.postURL = postURL
	case <-ctx.Done():
		c.close()
		return ctx.Err()
	case <-connectTimer.C:
		c.close()
		return fmt.Errorf("timeout waiting for SSE endpoint initialization (%s)", c.connectTimeout)
	}

	return c.completeHandshake()
}

func (c *mcpClient) resolveEndpointURL(endpoint string) string {
	if strings.TrimSpace(endpoint) == "" {
		return ""
	}
	base, err := url.Parse(c.config.URL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return ""
	}
	ref, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || ref.User != nil {
		return ""
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != base.Scheme || !strings.EqualFold(resolved.Host, base.Host) || resolved.User != nil {
		return ""
	}
	return resolved.String()
}

func (c *mcpClient) failPendingRequests() {
	c.requestMu.Lock()
	c.closed = true
	for id, ch := range c.requests {
		close(ch)
		delete(c.requests, id)
	}
	c.requestMu.Unlock()
}

func (c *mcpClient) healthy() bool {
	c.requestMu.Lock()
	defer c.requestMu.Unlock()
	return !c.closed && !c.dirty.Load()
}

func (c *mcpClient) isInitialized() bool {
	if c == nil {
		return false
	}
	c.requestMu.Lock()
	defer c.requestMu.Unlock()
	return c.initialized
}

func (c *mcpClient) close() {
	c.closeOnce.Do(func() {
		// Cancel and stop the child before waiting for a writer that may be
		// blocked on the child's full stdin pipe.
		if c.cancel != nil {
			c.cancel()
		}
		c.requestMu.Lock()
		c.closed = true
		cmd := c.cmd
		processDone := c.processDone
		sseBody := c.sseBody
		c.sseBody = nil
		sseTransport := c.sseTransport
		c.sseTransport = nil
		c.requestMu.Unlock()

		if cmd != nil && cmd.Process != nil {
			_ = process.KillProcessGroup(cmd)
		}
		c.writeMu.Lock()
		if c.stdin != nil {
			_ = c.stdin.Close()
			c.stdin = nil
		}
		c.writeMu.Unlock()

		if sseBody != nil {
			_ = sseBody.Close()
		}
		if processDone != nil {
			waitTimer := time.NewTimer(2 * time.Second)
			select {
			case <-processDone:
			case <-waitTimer.C:
			}
			waitTimer.Stop()
		}
		c.failPendingRequests()
		if sseTransport != nil {
			sseTransport.CloseIdleConnections()
		}
		if c.client != nil {
			c.client.CloseIdleConnections()
		}
	})
}

func (c *mcpClient) handleMessage(data string) {
	trimmed := strings.TrimSpace(data)
	if strings.HasPrefix(trimmed, "[") {
		var batch []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &batch); err != nil {
			return
		}
		for _, entry := range batch {
			c.handleSingleMessage(string(entry))
		}
		return
	}
	c.handleSingleMessage(trimmed)
}

func (c *mcpClient) handleSingleMessage(data string) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal([]byte(data), &msg); err != nil {
		return
	}
	if msg.Method == "notifications/tools/list_changed" {
		c.dirty.Store(true)
	}
	// Server-to-client JSON-RPC requests carry both "method" and "id".
	// Ignore them here so their IDs never collide with in-flight client RPCs.
	if msg.Method != "" || len(msg.ID) == 0 {
		return
	}

	var parsedID int64
	if err := json.Unmarshal(msg.ID, &parsedID); err != nil {
		var idStr string
		if json.Unmarshal(msg.ID, &idStr) != nil {
			return
		}
		val, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			return
		}
		parsedID = val
	}

	c.requestMu.Lock()
	if ch, exists := c.requests[parsedID]; exists {
		delete(c.requests, parsedID)
		select {
		case ch <- data:
		default:
		}
	}
	c.requestMu.Unlock()
}

func (c *mcpClient) prepareRPCRequest(method string, params any) (int64, chan string, []byte, error) {
	c.requestMu.Lock()
	if c.closed {
		c.requestMu.Unlock()
		return 0, nil, nil, fmt.Errorf("MCP server '%s' connection is closed", c.name)
	}
	id := c.nextID
	c.nextID++
	ch := make(chan string, 1)
	c.requests[id] = ch
	c.requestMu.Unlock()

	reqMap := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		reqMap["params"] = params
	}

	data, err := json.Marshal(reqMap)
	if err != nil {
		c.clearPendingRequest(id)
		return id, nil, nil, err
	}
	return id, ch, data, nil
}

func (c *mcpClient) clearPendingRequest(id int64) {
	c.requestMu.Lock()
	delete(c.requests, id)
	c.requestMu.Unlock()
}

func (c *mcpClient) awaitRPCResponse(ctx context.Context, id int64, ch <-chan string, closedFmt, timeoutMsg string, method string) (string, error) {
	select {
	case res, ok := <-ch:
		if !ok {
			return "", fmt.Errorf(closedFmt, method)
		}
		return res, nil
	case <-ctx.Done():
		c.clearPendingRequest(id)
		return "", fmt.Errorf("%s: %w", timeoutMsg, ctx.Err())
	}
}

func (c *mcpClient) requestWithTimeout(parent context.Context, method string, params any, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	stop := context.AfterFunc(c.context(), cancel)
	defer stop()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	id, ch, data, err := c.prepareRPCRequest(method, params)
	if err != nil {
		return "", err
	}
	mcpLog("[MCP Tx] method=%s bytes=%d [payload omitted]\n", method, len(data))

	if c.transport == mcpTransportStdio {
		if err := c.sendStdio(string(data)); err != nil {
			c.clearPendingRequest(id)
			return "", err
		}
		return c.awaitRPCResponse(
			ctx,
			id,
			ch,
			"stdio stream closed while waiting for '%s' response",
			fmt.Sprintf("request timeout waiting for '%s' response", method),
			method,
		)
	}

	resp, err := c.postJSON(ctx, data)
	if err != nil {
		c.clearPendingRequest(id)
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		if resp.StatusCode == http.StatusNotFound {
			c.dirty.Store(true)
		}
		c.clearPendingRequest(id)
		return "", fmt.Errorf("HTTP error %d", resp.StatusCode)
	}

	if c.transport == mcpTransportHTTP {
		return c.readHTTPResponse(ctx, resp, id, ch)
	}
	return c.awaitRPCResponse(ctx, id, ch, "MCP connection closed while waiting for '%s'", "request timeout or cancellation", method)
}

func (c *mcpClient) request(method string, params any) (string, error) {
	return c.requestWithTimeout(c.context(), method, params, c.requestTimeout())
}

func (c *mcpClient) handshake() error {
	params := map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]string{
			"name":    "loop-client",
			"version": buildinfo.Version,
		},
	}

	res, err := c.request("initialize", params)
	if err != nil {
		return err
	}
	var initialized struct {
		ProtocolVersion string           `json:"protocolVersion"`
		Capabilities    *mcpCapabilities `json:"capabilities"`
	}
	if err := decodeRPCResponse(res, &initialized); err != nil {
		return err
	}
	c.requestMu.Lock()
	c.protocolVersion = initialized.ProtocolVersion
	c.capabilities = initialized.Capabilities
	c.requestMu.Unlock()

	data, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	mcpLog("[MCP Tx Notification] bytes=%d [payload omitted]\n", len(data))

	if c.transport == mcpTransportStdio {
		if err := c.sendStdio(string(data)); err != nil {
			return fmt.Errorf("failed to send MCP initialized notification: %w", err)
		}
		c.requestMu.Lock()
		c.initialized = true
		c.requestMu.Unlock()
		return nil
	}

	ctx, cancel := context.WithTimeout(c.context(), 5*time.Second)
	defer cancel()
	resp, err := c.postJSON(ctx, data)
	if err != nil {
		return fmt.Errorf("failed to send MCP initialized notification: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("MCP initialized notification returned HTTP %d", resp.StatusCode)
	}
	c.requestMu.Lock()
	c.initialized = true
	c.requestMu.Unlock()
	return nil
}

func (c *mcpClient) listTools() ([]MCPTool, error) {
	c.requestMu.Lock()
	initialized := c.initialized
	caps := c.capabilities
	c.requestMu.Unlock()
	if !initialized {
		return nil, fmt.Errorf("client not initialized")
	}
	if caps != nil && caps.Tools == nil {
		return nil, nil
	}

	const maxPages = 100
	var tools []MCPTool
	var cursor string
	seenCursors := make(map[string]bool)
	seenNames := make(map[string]bool)
	for page := range maxPages {
		var params any
		if cursor != "" {
			params = map[string]string{"cursor": cursor}
		}
		res, err := c.request("tools/list", params)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch MCP tools page %d: %w", page+1, err)
		}
		var result struct {
			Tools      []MCPTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := decodeRPCResponse(res, &result); err != nil {
			return nil, fmt.Errorf("invalid MCP tools page %d: %w", page+1, err)
		}
		for _, entry := range result.Tools {
			if seenNames[entry.Name] {
				return nil, fmt.Errorf("duplicate MCP tool name %q across pages", entry.Name)
			}
			seenNames[entry.Name] = true
			tools = append(tools, entry)
		}
		if result.NextCursor == "" {
			return tools, nil
		}
		if seenCursors[result.NextCursor] {
			return nil, fmt.Errorf("MCP tools/list returned a repeated cursor")
		}
		seenCursors[result.NextCursor] = true
		cursor = result.NextCursor
	}
	return nil, fmt.Errorf("MCP tools/list exceeded %d pages", maxPages)
}
