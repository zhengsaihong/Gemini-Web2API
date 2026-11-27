package accounts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Mag1cFall/Gemini-Web2API/internal/auth"
	"github.com/Mag1cFall/Gemini-Web2API/internal/chromeauth"
	"github.com/Mag1cFall/Gemini-Web2API/internal/logging"
	"github.com/Mag1cFall/Gemini-Web2API/internal/proxypool"
)

// BrowserLoginProxy 为浏览器和导入验证选定同一个出口。
func (m *Manager) BrowserLoginProxy(proxy string) (string, error) {
	if proxy == proxypool.Direct {
		return "", nil
	}
	fixed, err := chromeauth.ValidateProxy(proxy)
	if err != nil {
		return "", err
	}
	return cmp.Or(fixed, m.importProxy()), nil
}

// BrowserRelogin 用账号当前出口准备原位更新认证状态。
func (m *Manager) BrowserRelogin(id string) (string, func(context.Context, []auth.StateCookie) error, error) {
	unlock := m.operate(id)
	defer unlock()
	m.mu.Lock()
	entry := m.accounts[id]
	m.mu.Unlock()
	if entry == nil {
		return "", nil, errors.New("账号已不存在")
	}
	metadata := entry.account.File.Metadata()
	if metadata.OAuth != nil {
		return "", nil, errors.New("此账号使用 Chrome 续签，请通过原 Chrome 个人资料重新登录")
	}
	email := ""
	if client := m.pool.Client(id); client != nil {
		email = strings.TrimSpace(client.Email())
	}
	if email == "" {
		// Gmail 用户名只含字母、数字和点，导入时账号 ID 中的连字符对应点。
		local, ok := strings.CutSuffix(id, "-gmail-com")
		if local == "" || !ok {
			return "", nil, errors.New("原账号缺少可核对的邮箱，请从导入账号页登录")
		}
		email = strings.ReplaceAll(local, "-", ".") + "@gmail.com"
	}
	egress := entry.account.ProxyURL
	return egress, func(ctx context.Context, cookies []auth.StateCookie) error {
		verified, err := chromeauth.VerifyBrowserSession(ctx, cookies, metadata, egress, email)
		if err != nil {
			return err
		}
		defer m.operate(id)()
		m.mu.Lock()
		current := m.accounts[id]
		m.mu.Unlock()
		if current != entry || current.account.ProxyURL != egress {
			return errors.New("账号配置已变更，请重开登录窗口")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		file := entry.account.File
		if err := file.ReplaceBrowserSession(verified); err != nil {
			return err
		}
		return m.activateImportedAccount(file.Account(), entry)
	}, nil
}

// ImportBrowserLogin 识别隔离窗口中登录的账号，并用原有导入流程验证及保存。
func (m *Manager) ImportBrowserLogin(ctx context.Context, cookies []auth.StateCookie, proxy, egress string) error {
	data, err := json.Marshal(cookies)
	if err != nil {
		return err
	}
	if len(cookies) == 0 {
		return errors.New("请先在窗口中完成 Gemini 登录")
	}
	found, err := chromeauth.DiscoverCookieAccounts(ctx, string(data), proxy, egress)
	if err != nil {
		return errors.New(logging.SanitizeError(err.Error()))
	}
	account := found[0]
	id := chromeauth.AccountID(account.Email)
	defer m.operate(id)()
	m.mu.Lock()
	previous := m.accounts[id]
	m.mu.Unlock()
	if previous != nil && previous.account.File.Metadata().OAuth != nil {
		return errors.New("该账号已通过 Chrome 导入并配置续签，请沿用原导入方式更新登录")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path, _, err := chromeauth.ImportCookies(ctx, chromeauth.CookieImportOptions{
		Cookies: string(data), ID: id, Output: m.Settings().AuthDir, Proxy: proxy,
		RequestProxy: egress, AuthUser: account.AuthUser,
	})
	if err != nil {
		return errors.New(logging.SanitizeError(err.Error()))
	}
	file, err := auth.Load(path)
	if err != nil {
		return err
	}
	return m.activateImportedAccount(file.Account(), previous)
}
