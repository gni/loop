package agent

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/gni/loop/pkg/transport/sse"
)

func (c *mcpClient) startHTTP() error {
	c.transport = mcpTransportHTTP
	c.postURL = c.config.URL
	return c.completeHandshake()
}

func (c *mcpClient) readHTTPResponse(ctx context.Context, response *http.Response, id int64, result <-chan string) (string, error) {
	defer c.clearPendingRequest(id)
	if sessionID := response.Header.Get("Mcp-Session-Id"); sessionID != "" {
		c.requestMu.Lock()
		c.sessionID = sessionID
		c.requestMu.Unlock()
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	switch mediaType {
	case "application/json":
		data, err := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
		if err != nil {
			return "", err
		}
		if len(data) > 8<<20 {
			return "", fmt.Errorf("MCP response exceeds 8 MiB")
		}
		c.handleMessage(string(data))
	case "text/event-stream":
		reader := sse.NewReader(response.Body)
		for {
			event, err := reader.Read(ctx)
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", err
			}
			c.handleMessage(event.Data)
			select {
			case value, ok := <-result:
				if !ok {
					return "", fmt.Errorf("MCP connection closed")
				}
				return value, nil
			default:
			}
		}
	default:
		return "", fmt.Errorf("unsupported MCP content type %q", response.Header.Get("Content-Type"))
	}
	select {
	case value, ok := <-result:
		if !ok {
			return "", fmt.Errorf("MCP connection closed")
		}
		return value, nil
	default:
		return "", fmt.Errorf("MCP response omitted request %d", id)
	}
}
