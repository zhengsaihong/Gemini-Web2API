package camoufoxnative

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// bidiCommandTimeout 为单条 BiDi 命令等待响应的最长时间
const bidiCommandTimeout = 12 * time.Second

type bidiClient struct {
	connection *websocket.Conn
	// writeLock 串行化连接写入
	writeLock sync.Mutex
	mu        sync.Mutex
	nextID    int
	pending   map[int]bidiPending
	failure   error
	done      chan struct{}
	listener  func(map[string]any)
}

// bidiPending 是等待响应的一条命令
type bidiPending struct {
	method   string
	response chan bidiResponse
}

type bidiCommandError struct {
	method  string
	code    string
	message string
}

func (err *bidiCommandError) Error() string {
	return fmt.Sprintf("BiDi %s 失败: %s", err.method, err.code+": "+err.message)
}

// newBiDiClient 创建 WebDriver BiDi 客户端，读取协程按命令 ID 交付响应并分发事件，多条命令可同时等待响应
func newBiDiClient(connection *websocket.Conn) *bidiClient {
	client := &bidiClient{
		connection: connection,
		pending:    make(map[int]bidiPending),
		done:       make(chan struct{}),
	}
	go client.read()
	return client
}

type bidiResponse struct {
	result map[string]any
	err    error
}

// command 发送一条 BiDi 命令并等待其响应，调用方取消或超过 bidiCommandTimeout 时立即返回，迟到的响应被丢弃
func (client *bidiClient) command(ctx context.Context, method string, params map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, bidiCommandTimeout)
	defer cancel()
	response := make(chan bidiResponse, 1)
	client.mu.Lock()
	if client.failure != nil {
		failure := client.failure
		client.mu.Unlock()
		return nil, failure
	}
	client.nextID++
	id := client.nextID
	client.pending[id] = bidiPending{method: method, response: response}
	client.mu.Unlock()
	if err := client.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		client.forget(id)
		return nil, err
	}
	select {
	case result := <-response:
		return result.result, result.err
	case <-ctx.Done():
		client.forget(id)
		return nil, ctx.Err()
	}
}

// write 写出一条消息
func (client *bidiClient) write(message map[string]any) error {
	client.writeLock.Lock()
	defer client.writeLock.Unlock()
	if err := client.connection.SetWriteDeadline(time.Now().Add(bidiCommandTimeout)); err != nil {
		return err
	}
	return client.connection.WriteJSON(message)
}

// forget 移除不再等待响应的命令
func (client *bidiClient) forget(id int) {
	client.mu.Lock()
	delete(client.pending, id)
	client.mu.Unlock()
}

// read 读取连接上的全部消息：带 ID 的交付给等待的命令，其余作为事件处理；连接出错时结束全部等待中的命令与通道
func (client *bidiClient) read() {
	for {
		var message map[string]any
		if err := client.connection.ReadJSON(&message); err != nil {
			client.fail(err)
			return
		}
		if id, ok := number(message["id"]); ok {
			client.respond(int(id), message)
			continue
		}
		client.observe(message)
	}
}

// respond 把响应交给等待该 ID 的命令
func (client *bidiClient) respond(id int, message map[string]any) {
	client.mu.Lock()
	pending, ok := client.pending[id]
	delete(client.pending, id)
	client.mu.Unlock()
	if !ok {
		return
	}
	if message["type"] != "success" {
		code, _ := message["error"].(string)
		detail, _ := message["message"].(string)
		pending.response <- bidiResponse{err: &bidiCommandError{method: pending.method, code: code, message: detail}}
		return
	}
	result, _ := message["result"].(map[string]any)
	pending.response <- bidiResponse{result: result}
}

// fail 记录连接失败并结束全部等待中的命令与通道
func (client *bidiClient) fail(err error) {
	failure := fmt.Errorf("BiDi 连接已断开: %w", err)
	client.mu.Lock()
	client.failure = failure
	pending := client.pending
	client.pending = nil
	client.mu.Unlock()
	close(client.done)
	for _, item := range pending {
		item.response <- bidiResponse{err: failure}
	}

}

// setListener 设置接收 BiDi 事件的函数
func (client *bidiClient) setListener(listener func(map[string]any)) {
	client.mu.Lock()
	client.listener = listener
	client.mu.Unlock()
}

func (client *bidiClient) observe(message map[string]any) {
	client.mu.Lock()
	listener := client.listener
	client.mu.Unlock()
	if listener != nil && message["type"] == "event" {
		listener(message)
	}
}

func (client *bidiClient) evaluate(ctx context.Context, contextID, expression string) (map[string]any, error) {
	result, err := client.command(ctx, "script.evaluate", map[string]any{
		"expression":   expression,
		"target":       map[string]any{"context": contextID},
		"awaitPromise": true,
	})
	if err != nil {
		return nil, err
	}
	if result["type"] == "exception" {
		encoded, _ := json.Marshal(result)
		return nil, fmt.Errorf("页面表达式异常: %s", encoded)
	}
	remote, _ := result["result"].(map[string]any)
	return remote, nil
}

func (client *bidiClient) evaluateString(ctx context.Context, contextID, expression string) (string, error) {
	result, err := client.evaluate(ctx, contextID, expression)
	if err != nil {
		return "", err
	}
	value, _ := result["value"].(string)
	return value, nil
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func number(value any) (float64, bool) {
	switch item := value.(type) {
	case float64:
		return item, true
	case int:
		return float64(item), true
	default:
		return 0, false
	}
}
