package camoufoxnative

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mag1cFall/Gemini-Web2API/internal/proxydial"
	"github.com/gofrs/flock"
)

var bidiEndpointPattern = regexp.MustCompile(`ws://[^\s]+`)

const browserProcessCloseTimeout = 5 * time.Second

type browserProcess struct {
	command *exec.Cmd
	done    chan struct{}
	waitErr error
	profile string
	lock    *flock.Flock
	tree    browserTree
}

// launchBrowser 启动 Camoufox 并返回原生 WebDriver BiDi 端点
func launchBrowser(ctx context.Context, executable, proxy string) (*browserProcess, string, error) {
	// 让 HTTP 请求和页面中的浏览器标识使用同一套 Windows Firefox 配置。
	major, _, _ := strings.Cut(camoufoxRelease, ".")
	const platform = "Windows NT 10.0; Win64; x64"
	userAgent := fmt.Sprintf("Mozilla/5.0 (%s; rv:%s.0) Gecko/20100101 Firefox/%s.0", platform, major, major)
	config, err := json.Marshal(map[string]string{
		"headers.User-Agent":   userAgent,
		"navigator.userAgent":  userAgent,
		"navigator.appVersion": "5.0 (Windows)",
		"navigator.oscpu":      platform,
		"navigator.platform":   "Win32",
	})
	if err != nil {
		return nil, "", fmt.Errorf("编码 Camoufox 浏览器配置: %w", err)
	}
	environment := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "CAMOU_CONFIG_")
	})
	environment = append(environment, "CAMOU_CONFIG_1="+string(config))
	profile, profileLock, err := createProfile()
	if err != nil {
		return nil, "", err
	}
	relay, proxyValue, err := browserProxy(proxy)
	if err != nil {
		_ = removeProfile(profile, profileLock)
		return nil, "", err
	}
	display := false
	launched := false
	defer func() {
		if relay != nil && !launched {
			_ = relay.Close()
		}
		if display && !launched {
			releaseVirtualDisplay()
		}
	}()
	prefs, err := firefoxPreferences(proxyValue)
	if err != nil {
		_ = removeProfile(profile, profileLock)
		return nil, "", err
	}
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" {
		name, err := acquireVirtualDisplay()
		if err != nil {
			_ = removeProfile(profile, profileLock)
			return nil, "", err
		}
		display = true
		environment = append(environment, "DISPLAY="+name)
	}
	if err := writeUserJS(profile, prefs); err != nil {
		_ = removeProfile(profile, profileLock)
		return nil, "", err
	}
	// Camoufox 的临时目录指向自身 profile
	environment = append(environment, "TMP="+profile, "TEMP="+profile, "TMPDIR="+profile)
	arguments := []string{"--remote-debugging-port=0", "-no-remote", "-headless", "-profile", profile}
	command := exec.Command(executable, arguments...)
	command.Env = environment
	configureBrowserProcess(command)
	stdout, err := command.StdoutPipe()
	if err != nil {
		_ = removeProfile(profile, profileLock)
		return nil, "", err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		_ = removeProfile(profile, profileLock)
		return nil, "", err
	}
	if err := command.Start(); err != nil {
		_ = removeProfile(profile, profileLock)
		return nil, "", fmt.Errorf("启动 Camoufox: %w", err)
	}
	tree, err := attachBrowserProcess(command)
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		_ = removeProfile(profile, profileLock)
		return nil, "", fmt.Errorf("绑定 Camoufox 进程: %w", err)
	}
	process := &browserProcess{
		command: command,
		done:    make(chan struct{}),
		profile: profile,
		lock:    profileLock,
		tree:    tree,
	}
	launched = true
	go func() {
		waitErr := command.Wait()
		if relay != nil {
			_ = relay.Close()
		}
		if display {
			releaseVirtualDisplay()
		}
		process.waitErr = waitErr
		close(process.done)
	}()
	endpoints := make(chan string, 2)
	output := &browserOutput{}
	var scanned sync.WaitGroup
	scanned.Go(func() { scanBrowserOutput(stdout, endpoints, output) })
	scanned.Go(func() { scanBrowserOutput(stderr, endpoints, output) })
	const timeout = 45 * time.Second
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case endpoint := <-endpoints:
		return process, normalizeBiDiEndpoint(endpoint), nil
	case <-process.done:
		err := process.waitErr
		_ = process.Close()
		scanned.Wait()
		if err == nil {
			err = errors.New("Camoufox 在报告 BiDi 端点前退出")
		}
		return nil, "", output.exitError(err, executable)
	case <-timer.C:
		_ = process.Close()
		return nil, "", fmt.Errorf("等待 Camoufox BiDi 端点超时: %s", timeout)
	case <-ctx.Done():
		_ = process.Close()
		return nil, "", ctx.Err()
	}
}

// Close 关闭 Camoufox 并删除隔离 profile
func (process *browserProcess) Close() error {
	if process == nil {
		return nil
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), browserProcessCloseTimeout)
	defer cancel()
	closeErr := terminateBrowserProcess(closeCtx, process)
	select {
	case <-process.done:
	case <-closeCtx.Done():
		closeErr = errors.Join(closeErr, fmt.Errorf("等待 Camoufox 进程退出: %w", closeCtx.Err()))
	}
	releaseBrowserTree(process.tree)
	return errors.Join(closeErr, removeProfile(process.profile, process.lock))
}

// browserOutput 保存 Camoufox 或 Xvfb 最近输出的行，进程在报告 BiDi 端点或显示号前退出时写入错误
type browserOutput struct {
	mu    sync.Mutex
	lines []string
}

// browserOutputLines 是退出错误中保留的输出行数
const browserOutputLines = 20

// missingLibrary 匹配动态链接器报告缺少的共享库名
var missingLibrary = regexp.MustCompile(`([^\s:]+\.so[^\s:]*): cannot open shared object file`)

func (output *browserOutput) add(line string) {
	output.mu.Lock()
	defer output.mu.Unlock()
	output.lines = append(output.lines, line)
	if len(output.lines) > browserOutputLines {
		output.lines = output.lines[1:]
	}
}

// exitError 在 err 后附上 Camoufox 最近的输出；输出报告缺少系统运行库时只写明 executable 缺少的全部系统库，Debian 系发行版另附安装命令
func (output *browserOutput) exitError(err error, executable string) error {
	output.mu.Lock()
	defer output.mu.Unlock()
	if len(output.lines) == 0 {
		return err
	}
	text := strings.Join(output.lines, "\n")
	reported := missingLibrary.FindAllStringSubmatch(text, -1)
	if len(reported) == 0 {
		return fmt.Errorf("Camoufox 在报告 BiDi 端点前退出（%w）：%s", err, text)
	}
	libraries := missingLibraries(executable)
	for _, match := range reported {
		if !slices.Contains(libraries, match[1]) {
			libraries = append(libraries, match[1])
		}
	}
	if command := runtimeInstallCommand(); command != "" {
		return fmt.Errorf("Camoufox 缺少系统运行库 %s，执行 %s 后重试（%w）", strings.Join(libraries, ", "), command, err)
	}
	return fmt.Errorf("Camoufox 缺少系统运行库 %s，安装提供这些库的系统包后重试（%w）", strings.Join(libraries, ", "), err)
}

// lddMissing 匹配 ldd 报告找不到的共享库名
var lddMissing = regexp.MustCompile(`(?m)^\s*(\S+) => not found`)

// missingLibraries 以 ldd 检查 Camoufox 主程序与 dependentlibs.list 列出的随包库，随包库从 Camoufox 目录解析，返回系统缺少的全部共享库
func missingLibraries(executable string) []string {
	directory := filepath.Dir(executable)
	targets := []string{executable}
	if list, err := os.ReadFile(filepath.Join(directory, "dependentlibs.list")); err == nil {
		for _, name := range strings.Fields(string(list)) {
			targets = append(targets, filepath.Join(directory, name))
		}
	}
	command := exec.Command("ldd", targets...)
	command.Env = append(os.Environ(), "LD_LIBRARY_PATH="+directory)
	report, _ := command.Output()
	var libraries []string
	for _, match := range lddMissing.FindAllStringSubmatch(string(report), -1) {
		if !slices.Contains(libraries, match[1]) {
			libraries = append(libraries, match[1])
		}
	}
	slices.Sort(libraries)
	return libraries
}

// aptRuntimePackages 是 Debian 与 Ubuntu 上提供 Camoufox 运行库与 Xvfb 的依赖表达式，ALSA 库自 Ubuntu 24.04 与 Debian 13 起由 libasound2t64 提供
const aptRuntimePackages = "libgtk-3-0, libasound2t64 | libasound2, libx11-xcb1, xvfb"

// debianRelease 匹配 /etc/os-release 中 Debian 系发行版的 ID 或 ID_LIKE
var debianRelease = regexp.MustCompile(`(?m)^ID(_LIKE)?=.*\b(debian|ubuntu)\b`)

// runtimeInstallCommand 返回本机安装 Camoufox 运行库与 Xvfb 的命令，不是 Debian 系发行版时返回空串
func runtimeInstallCommand() string {
	release, err := os.ReadFile("/etc/os-release")
	if err != nil || !debianRelease.Match(release) {
		return ""
	}
	sudo := "sudo "
	if os.Geteuid() == 0 {
		sudo = ""
	}
	return sudo + "apt-get update && " + sudo + `apt-get satisfy -y "` + aptRuntimePackages + `"`
}

func scanBrowserOutput(reader io.Reader, endpoints chan<- string, output *browserOutput) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		output.add(line)
		if endpoint := bidiEndpointPattern.FindString(line); strings.HasPrefix(line, "WebDriver BiDi listening on ") && endpoint != "" {
			select {
			case endpoints <- endpoint:
			default:
			}
		}
	}
}

func normalizeBiDiEndpoint(endpoint string) string {
	parsed, err := url.Parse(endpoint)
	if err == nil && (parsed.Path == "" || parsed.Path == "/") {
		parsed.Path = "/session"
		return parsed.String()
	}
	return endpoint
}

// xvfbArguments 为 Camoufox 官方启动器虚拟显示的 Xvfb 参数
var xvfbArguments = []string{
	"-displayfd", "3", "-screen", "0", "1x1x24", "-ac", "-nolisten", "tcp",
	"-extension", "RENDER", "+extension", "GLX", "-extension", "COMPOSITE", "-extension", "XVideo",
	"-extension", "XVideo-MotionCompensation", "-extension", "XINERAMA", "-fp", "built-ins", "-nocursor", "-br",
}

// virtualDisplay 是本进程全部无头 Camoufox 共用的 Xvfb 与使用中的浏览器数
var virtualDisplay struct {
	sync.Mutex
	command *exec.Cmd
	name    string
	users   int
}

// acquireVirtualDisplay 返回共用 Xvfb 的显示名，没有浏览器在用时启动 Xvfb
func acquireVirtualDisplay() (string, error) {
	virtualDisplay.Lock()
	defer virtualDisplay.Unlock()
	if virtualDisplay.users == 0 {
		command, name, err := startVirtualDisplay()
		if err != nil {
			return "", err
		}
		virtualDisplay.command, virtualDisplay.name = command, name
	}
	virtualDisplay.users++
	return virtualDisplay.name, nil
}

// releaseVirtualDisplay 释放一次共用 Xvfb，最后一个浏览器释放时结束 Xvfb
func releaseVirtualDisplay() {
	virtualDisplay.Lock()
	defer virtualDisplay.Unlock()
	virtualDisplay.users--
	if virtualDisplay.users == 0 {
		stopVirtualDisplay(virtualDisplay.command)
	}
}

// startVirtualDisplay 启动供无头 Camoufox 使用 GLX 的 Xvfb，返回进程与显示名
func startVirtualDisplay() (*exec.Cmd, string, error) {
	path, err := exec.LookPath("Xvfb")
	if err != nil {
		if command := runtimeInstallCommand(); command != "" {
			return nil, "", fmt.Errorf("没有 DISPLAY 时 Camoufox 需要 Xvfb，执行 %s 后重试: %w", command, err)
		}
		return nil, "", fmt.Errorf("没有 DISPLAY 时 Camoufox 需要 Xvfb: %w", err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, "", err
	}
	defer reader.Close()
	command := exec.Command(path, xvfbArguments...)
	command.ExtraFiles = []*os.File{writer}
	command.Env = append(os.Environ(), "__GLX_VENDOR_LIBRARY_NAME=mesa", "LIBGL_ALWAYS_SOFTWARE=1")
	stderr, err := command.StderrPipe()
	if err != nil {
		_ = writer.Close()
		return nil, "", err
	}
	err = command.Start()
	_ = writer.Close()
	if err != nil {
		return nil, "", fmt.Errorf("启动 Xvfb: %w", err)
	}
	output := &browserOutput{}
	drained := make(chan struct{})
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			output.add(scanner.Text())
		}
		close(drained)
	}()
	number, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		<-drained
		stopVirtualDisplay(command)
		return nil, "", fmt.Errorf("Xvfb 在报告显示号前退出：%s", strings.Join(output.lines, "\n"))
	}
	return command, ":" + strings.TrimSpace(number), nil
}

// stopVirtualDisplay 结束 Xvfb 并回收进程
func stopVirtualDisplay(command *exec.Cmd) {
	_ = command.Process.Kill()
	_ = command.Wait()
}

// browserProxy 为带账号密码的代理启动本机 SOCKS5 中转，返回浏览器使用的代理 URL
func browserProxy(value string) (*proxydial.Relay, string, error) {
	if value == "" {
		return nil, "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return nil, "", errors.New("浏览器代理 URL 无效")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	switch parsed.Scheme {
	case "socks4", "socks4a":
		return nil, parsed.String(), nil
	case "socks5h":
		parsed.Scheme = "socks5"
	case "http", "https", "socks5":
	default:
		return nil, "", errors.New("浏览器代理协议无效")
	}
	relay, err := proxydial.StartRelay(parsed)
	if err != nil {
		return nil, "", err
	}
	return relay, "socks5://" + relay.Addr().String(), nil
}

func firefoxPreferences(proxyValue string) (map[string]any, error) {
	prefs := map[string]any{
		"remote.active-protocols":           1,
		"browser.shell.checkDefaultBrowser": false,
		"network.proxy.type":                0,
	}
	if proxyValue == "" {
		return prefs, nil
	}
	parsed, err := url.Parse(proxyValue)
	if err != nil {
		return nil, errors.New("浏览器代理 URL 无效")
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		return nil, errors.New("浏览器代理端口无效")
	}
	prefs["network.proxy.type"] = 1
	prefs["network.proxy.socks"] = parsed.Hostname()
	prefs["network.proxy.socks_port"] = port
	if parsed.Scheme == "socks4" || parsed.Scheme == "socks4a" {
		prefs["network.proxy.socks_version"] = 4
		prefs["network.proxy.socks4_remote_dns"] = parsed.Scheme == "socks4a"
	} else {
		prefs["network.proxy.socks_version"] = 5
		prefs["network.proxy.socks_remote_dns"] = true
	}
	return prefs, nil
}

func writeUserJS(profile string, prefs map[string]any) error {
	keys := make([]string, 0, len(prefs))
	for key := range prefs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	for _, key := range keys {
		value, err := firefoxPrefLiteral(prefs[key])
		if err != nil {
			return fmt.Errorf("Firefox pref %s: %w", key, err)
		}
		builder.WriteString("user_pref(")
		builder.WriteString(strconv.Quote(key))
		builder.WriteString(", ")
		builder.WriteString(value)
		builder.WriteString(");\n")
	}
	if err := os.WriteFile(filepath.Join(profile, "user.js"), []byte(builder.String()), 0o600); err != nil {
		return fmt.Errorf("写入 Camoufox profile: %w", err)
	}
	return nil
}

func firefoxPrefLiteral(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		return strconv.Quote(typed), nil
	case bool:
		return strconv.FormatBool(typed), nil
	case int:
		return strconv.Itoa(typed), nil
	default:
		return "", fmt.Errorf("不支持 %T", value)
	}
}
