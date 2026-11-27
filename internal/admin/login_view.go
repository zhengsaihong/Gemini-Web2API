package admin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Mag1cFall/Gemini-Web2API/internal/auth"
	"github.com/Mag1cFall/Gemini-Web2API/internal/camoufoxnative"
	"github.com/Mag1cFall/Gemini-Web2API/internal/logging"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

var loginViewUpgrader = websocket.Upgrader{}

func (h *handler) browserLogin(c *gin.Context) {
	request := c.Request
	origin := request.Header.Get("Origin")
	if !strings.HasPrefix(origin, "https://") && !browserLoginIsLoopback(c) {
		writeError(c, http.StatusForbidden, "browser_login_requires_https", "远程浏览器登录需要 HTTPS")
		return
	}
	select {
	case h.browserLoginSlot <- struct{}{}:
		defer func() { <-h.browserLoginSlot }()
	default:
		writeError(c, http.StatusConflict, "browser_login_busy", "已有浏览器登录窗口打开")
		return
	}
	connection, err := loginViewUpgrader.Upgrade(c.Writer, request, nil)
	if err != nil {
		return
	}
	defer connection.Close()
	connection.SetReadLimit(4096)
	_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
	var input struct {
		Proxy string `json:"proxy"`
	}
	if err := connection.ReadJSON(&input); err != nil {
		return
	}
	_ = connection.SetReadDeadline(time.Time{})

	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	go func() {
		select {
		case <-h.Stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	proxy := strings.TrimSpace(input.Proxy)
	view := camoufoxnative.NewLiveView()
	view.Serve(ctx, connection, func(ctx context.Context) error {
		var egress string
		var save func(context.Context, []auth.StateCookie) error
		var err error
		if id := c.Param("id"); id != "" {
			egress, save, err = h.Accounts.BrowserRelogin(id)
		} else {
			egress, err = h.Accounts.BrowserLoginProxy(proxy)
			save = func(ctx context.Context, cookies []auth.StateCookie) error {
				return h.Accounts.ImportBrowserLogin(ctx, cookies, proxy, egress)
			}
		}
		if err != nil {
			return err
		}
		loginCtx, stop := context.WithTimeout(ctx, 10*time.Minute)
		defer stop()
		err = view.Login(loginCtx, egress, func(ctx context.Context, cookies []auth.StateCookie) error {
			if err := save(ctx, cookies); err != nil {
				return errors.New(logging.SanitizeError(err.Error()))
			}
			return nil
		})
		if errors.Is(loginCtx.Err(), context.DeadlineExceeded) {
			return errors.New("浏览器登录已超时")
		}
		if err != nil {
			return errors.New(logging.SanitizeError(err.Error()))
		}
		return nil
	})
}

// browserLoginIsLoopback checks the connection as well as the effective peer.
func browserLoginIsLoopback(c *gin.Context) bool {
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback() && loopbackRequest(c)
}
