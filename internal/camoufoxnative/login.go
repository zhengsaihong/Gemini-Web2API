package camoufoxnative

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Mag1cFall/Gemini-Web2API/internal/auth"
	"github.com/gorilla/websocket"
)

const geminiOrigin = "https://gemini.google.com"
const googleAccountsOrigin = "https://accounts.google.com"

// geminiSignInLink 从 Gemini 首页读取官网生成的登录地址，保留它指定的返回路径。
const geminiSignInLink = `(() => {
  if (location.origin === 'https://accounts.google.com') return location.origin;
  if (location.origin !== 'https://gemini.google.com') return '';
  const link = Array.from(document.links).find(anchor => {
    const url = new URL(anchor.href);
    if (url.origin !== 'https://accounts.google.com' || url.pathname !== '/ServiceLogin') return false;
    const target = url.searchParams.get('continue');
    return target && URL.canParse(target) && new URL(target).origin === location.origin;
  });
  return link?.href ?? '';
})()`

// Login 打开 Gemini 官网的 Google 登录，回到 Gemini 并取得认证会话后导入账号。
func (view *LiveView) Login(ctx context.Context, proxy string, save func(context.Context, []auth.StateCookie) error) (err error) {
	view.setStatus(liveViewStarting)
	executable, err := FindExecutable(ctx, proxy)
	if err != nil {
		return err
	}
	process, endpoint, err := launchBrowser(ctx, executable, proxy)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, process.Close()) }()
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	connection, _, err := dialer.DialContext(ctx, endpoint, nil)
	if err != nil {
		return fmt.Errorf("连接浏览器: %w", err)
	}
	defer connection.Close()
	client := newBiDiClient(connection)
	if _, err := client.command(ctx, "session.new", map[string]any{"capabilities": liveViewCapabilities}); err != nil {
		return err
	}
	tree, err := client.command(ctx, "browsingContext.getTree", map[string]any{"maxDepth": 0})
	if err != nil {
		return err
	}
	tabs, _ := tree["contexts"].([]any)
	if len(tabs) == 0 {
		return errors.New("浏览器没有初始页面")
	}
	tab, _ := tabs[0].(map[string]any)
	root, _ := tab["context"].(string)
	if root == "" {
		return errors.New("浏览器初始页面无效")
	}
	userAgent, err := client.evaluateString(ctx, root, "navigator.userAgent")
	if err != nil {
		return fmt.Errorf("读取登录浏览器标识: %w", err)
	}
	// Google 对 Camoufox 产品标识返回简版登录页，使用同版本 Gecko 的 Firefox 标识。
	if prefix, _, ok := strings.Cut(userAgent, " Camoufox/"); ok {
		major, _, _ := strings.Cut(camoufoxRelease, ".")
		if _, err := client.command(ctx, "emulation.setUserAgentOverride", map[string]any{
			"contexts":  []string{root},
			"userAgent": prefix + " Firefox/" + major + ".0",
		}); err != nil {
			return fmt.Errorf("设置登录浏览器标识: %w", err)
		}
	}
	stop, err := view.attach(ctx, client, root)
	if err != nil {
		return err
	}
	defer stop()
	if _, err := client.command(ctx, "browsingContext.setViewport", map[string]any{
		"context": root, "viewport": map[string]int{"width": 900, "height": 620}, "devicePixelRatio": 1,
	}); err != nil {
		return fmt.Errorf("设置登录窗口尺寸: %w", err)
	}
	if _, err := client.command(ctx, "browsingContext.navigate", map[string]any{
		"context": root, "url": geminiOrigin + "/app", "wait": "none",
	}); err != nil {
		return fmt.Errorf("无法打开 Gemini，请检查登录代理: %w", err)
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	poll := ticker.C
	signInStarted := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-client.done:
			return errors.New("登录浏览器已退出")
		case <-view.retry:
			view.setStatus(liveViewWaiting)
			poll = ticker.C
		case <-poll:
			if !signInStarted {
				entry, err := client.evaluateString(ctx, root, geminiSignInLink)
				if err != nil || entry == "" {
					continue
				}
				if entry != googleAccountsOrigin {
					if _, err := client.command(ctx, "browsingContext.navigate", map[string]any{
						"context": root, "url": entry, "wait": "none",
					}); err != nil {
						return fmt.Errorf("无法打开 Google 登录: %w", err)
					}
				}
				signInStarted = true
				view.setStatus(liveViewWaiting)
				continue
			}
			cookies, err := sessionCookies(ctx, client, view.activeContext())
			if err != nil || !hasGeminiSession(cookies) {
				continue
			}
			view.setStatus(liveViewSaving)
			attempt, cancel := context.WithTimeout(ctx, 75*time.Second)
			err = save(attempt, cookies)
			cancel()
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			poll = nil
			view.setRetry(err.Error())
		}
	}
}

func hasGeminiSession(cookies []auth.StateCookie) bool {
	for _, name := range []string{"SAPISID", "__Secure-1PSID"} {
		if !slices.ContainsFunc(cookies, func(cookie auth.StateCookie) bool {
			return cookie.Name == name && strings.EqualFold(strings.TrimPrefix(cookie.Domain, "."), "google.com")
		}) {
			return false
		}
	}
	return true
}

func sessionCookies(ctx context.Context, client *bidiClient, tab string) ([]auth.StateCookie, error) {
	address, err := client.evaluateString(ctx, tab, "location.origin")
	if err != nil || address != geminiOrigin {
		return nil, err
	}
	response, err := client.command(ctx, "storage.getCookies", map[string]any{})
	if err != nil {
		return nil, errors.New("读取浏览器会话失败")
	}
	items, _ := response["cookies"].([]any)
	cookies := make([]auth.StateCookie, 0, len(items))
	for _, item := range items {
		fields, _ := item.(map[string]any)
		domain, _ := fields["domain"].(string)
		switch strings.ToLower(domain) {
		case ".google.com", "google.com", "gemini.google.com", ".gemini.google.com", "accounts.google.com":
		default:
			continue
		}
		name, _ := fields["name"].(string)
		path, _ := fields["path"].(string)
		bytes, _ := fields["value"].(map[string]any)
		value, _ := bytes["value"].(string)
		if bytes["type"] == "base64" {
			decoded, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				continue
			}
			value = string(decoded)
		}
		if name == "" || value == "" || path == "" {
			continue
		}
		expires, _ := number(fields["expiry"])
		httpOnly, _ := fields["httpOnly"].(bool)
		secure, _ := fields["secure"].(bool)
		sameSite, _ := fields["sameSite"].(string)
		cookies = append(cookies, auth.StateCookie{
			Name: name, Value: value, Domain: domain, Path: path, Expires: expires,
			HTTPOnly: httpOnly, Secure: secure, SameSite: sameSite,
		})
	}
	return cookies, nil
}
