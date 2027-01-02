package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"mockit/internal/config"
	"mockit/internal/lifecycle"
	"mockit/internal/netaddr"
	"mockit/internal/upgrade"
)

// CLI wait 的超时范围。默认 25 分钟,略小于 get_review 单次 10 分钟的
// 2.5 轮,避免 agent 无限占用后台任务。
const (
	WaitDefaultTimeoutSeconds = 1500
	WaitMinTimeoutSeconds     = 1
	WaitMaxTimeoutSeconds     = 86400
)

const (
	waitRetryInitialInterval = time.Second
	waitRetryMaxInterval     = 30 * time.Second
)

// Wait 实现 CLI `mockit wait`:定位或拉起 serve 后长轮询一条提交,
// 裁决后输出与 mockit_get_review 相同的文本。stdout 只在最终结果出现;
// 日志与错误走 stderr。
func Wait(ctx context.Context, cfg *config.Config, id string, timeout time.Duration, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg == nil {
		cfg = config.Default()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	secs := int(timeout / time.Second)
	if strings.TrimSpace(id) == "" {
		fmt.Fprintln(stderr, "wait: id 不能为空")
		return 2
	}
	if timeout < WaitMinTimeoutSeconds*time.Second || timeout > WaitMaxTimeoutSeconds*time.Second || timeout%time.Second != 0 {
		fmt.Fprintf(stderr, "wait: --timeout 无效:须为 %d~%d 的整数秒,得 %d\n", WaitMinTimeoutSeconds, WaitMaxTimeoutSeconds, secs)
		return 2
	}
	s := &server{
		cfg:    cfg,
		out:    stdout,
		errOut: stderr,
		ensure: func() (*lifecycle.Lock, error) {
			return ensureServer(cfg, defaultSpawnServe)
		},
		listAddresses: netaddr.List,
		httpc:         &http.Client{Timeout: 60 * time.Second},
		// id 由提交结果直接给出,不会拿错;而后台命令的工作目录不一定是
		// 项目目录,按 cwd 比对只会误报「不是当前项目」,故置空不比。
		detectProject:  func() (string, string) { return "", "" },
		currentExePath: upgrade.CurrentExePath,
		waitSleep:      waitContextSleep,
		notices:        newNoticeBoard(),
	}
	return s.waitCommand(ctx, id, timeout, stdout, stderr)
}

// waitCommand 是可注入 server 依赖的内部实现,供测试直接覆盖 ensure、
// HTTP 行为与重试间隔。
func (s *server) waitCommand(ctx context.Context, id string, timeout time.Duration, stdout, stderr io.Writer) int {
	deadline := time.Now().Add(timeout)
	backoff := waitRetryInitialInterval
	var pending *submissionJSON
	var pendingLK *lifecycle.Lock
	var lk *lifecycle.Lock

	for {
		if ctx.Err() != nil {
			return 130
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}

		if lk == nil {
			var err error
			lk, err = s.resolveLock()
			if err != nil {
				if !s.waitRetry(ctx, &backoff, deadline) {
					return 130
				}
				continue
			}
			// serve 重启后端口可能漂移。即便新实例暂时还没返回详情,
			// 也让总超时的审核链接使用最新实例锁。
			if pending != nil {
				pendingLK = lk
			}
		}

		// API 的 wait 是整数秒。给总 deadline 前预留 HTTP 余量;总超时
		// 小于余量时按 1 秒发,请求 ctx 仍以总 deadline 为准。
		effectiveRemaining := remaining - waitHTTPMargin
		if effectiveRemaining < time.Second {
			effectiveRemaining = time.Second
		}
		waitSecs := int(math.Ceil(effectiveRemaining.Seconds()))
		if waitSecs > maxWaitSeconds {
			waitSecs = maxWaitSeconds
		}
		path := "/api/submissions/" + url.PathEscape(id) + "?wait=" + strconv.Itoa(waitSecs)

		pollCtx := ctx
		cancel := func() {}
		if time.Duration(waitSecs)*time.Second+waitHTTPMargin < remaining {
			pollCtx, cancel = context.WithTimeout(ctx, time.Duration(waitSecs)*time.Second+waitHTTPMargin)
		} else {
			pollCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		status, body, err := s.apiGetLong(pollCtx, apiBase(lk), path)
		cancel()

		if ctx.Err() != nil {
			return 130
		}
		if err != nil || status < 200 || status >= 300 {
			// 404 表示这条提交不存在,重试没有意义;其余请求失败按
			// serve 重启/断线处理,退避后重新定位。
			if status == http.StatusNotFound {
				fmt.Fprintln(stderr, apiErrText("等待", status, body))
				return 1
			}
			lk = nil
			if pollCtx.Err() != nil && time.Now().After(deadline) {
				break
			}
			if !s.waitRetry(ctx, &backoff, deadline) {
				return 130
			}
			continue
		}

		var d submissionJSON
		if err := json.Unmarshal(body, &d); err != nil {
			fmt.Fprintln(stderr, "详情响应解析失败: "+err.Error())
			return 1
		}
		if d.Status == "reviewed" {
			fmt.Fprint(stdout, s.renderReview(d, lk))
			return 0
		}

		pending = &d
		pendingLK = lk
		backoff = waitRetryInitialInterval
	}

	if ctx.Err() != nil {
		return 130
	}
	if pending == nil || pendingLK == nil {
		fmt.Fprintln(stderr, "等待超时:未能取得提交详情")
		return 1
	}
	fmt.Fprintf(stdout, "%s\n%s\n", s.renderReview(*pending, pendingLK), waitTimeoutInstruction(timeout))
	return 0
}

// waitRetry 睡退避间隔并翻倍(封顶)。返回 false 仅表示 ctx 被取消;
// 睡到总 deadline 时返回 true,由外层循环统一输出超时结果。
func (s *server) waitRetry(ctx context.Context, backoff *time.Duration, deadline time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	d := *backoff
	if rem := time.Until(deadline); rem < d {
		d = rem
	}
	if d <= 0 {
		return true
	}
	sleep := s.waitSleep
	if sleep == nil {
		sleep = waitContextSleep
	}
	if err := sleep(ctx, d); err != nil {
		return false
	}
	*backoff *= 2
	if *backoff > waitRetryMaxInterval {
		*backoff = waitRetryMaxInterval
	}
	return true
}

func waitContextSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func waitTimeoutInstruction(timeout time.Duration) string {
	minutes := int(timeout / time.Minute)
	if timeout%time.Minute != 0 {
		minutes++
	}
	return fmt.Sprintf("等了 %d 分钟还没有裁决。把以上链接再发给用户一次,告诉他审完回一句话;不要继续后台等待。", minutes)
}

// submitLinkInstruction 生成提交结果末尾的顺序要求。后台命令使用当前
// 二进制的绝对路径,路径里有空白时加引号,避免复制到 shell 后断词。
func (s *server) submitLinkInstruction(id string) string {
	if s.noWakeup {
		return "把以上审核链接全部写进本轮的最后一条消息(每个地址单独一行,写明用途,由用户挑能打开的),请用户选好后回一句话,然后结束本轮;等他回话再调 mockit_get_review(不传 wait)取结果。不要运行 mockit wait,也不要挂起等待:那样用户看不到链接。"
	}
	return fmt.Sprintf(`接下来按顺序做:
1. 能在后台运行命令的话(如 Claude Code 的 Bash 工具加 run_in_background),后台运行: %s —— 用户一裁决它就结束并给出结果,你会被自动唤醒。不能后台运行就跳过这步。
2. 把以上审核链接全部写进本轮的最后一条消息(每个地址单独一行,写明用途,由用户挑能打开的),然后结束本轮。没有后台等待的,请用户选好后回一句话,你再调 mockit_get_review 取结果。
不要在提交后直接调 mockit_get_review 挂起等待:工具调用之间写的文字用户多半看不到,他会不知道要去审。`, waitCommandText(s.currentExePathText(), id))
}

// clientLacksWakeup 按 initialize 的 clientInfo.name 判断。Codex 的后台命令
// 结束后不会唤醒 agent,让它跑 mockit wait 只会卡住本轮、链接发不出来。
func clientLacksWakeup(params json.RawMessage) bool {
	var p struct {
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}
	_ = json.Unmarshal(params, &p)
	return strings.Contains(strings.ToLower(p.ClientInfo.Name), "codex")
}

func (s *server) currentExePathText() string {
	exePath := s.currentExePath
	if exePath == nil {
		exePath = upgrade.CurrentExePath
	}
	path, err := exePath()
	if err != nil || strings.TrimSpace(path) == "" {
		return "mockit"
	}
	return path
}

func waitCommandText(exe, id string) string {
	return quoteExecutableForOS(exe, runtime.GOOS) + " wait " + id
}

func quoteExecutableForOS(path, goos string) string {
	if strings.TrimSpace(path) == "" {
		return "mockit"
	}
	if goos == "windows" {
		// Windows 上的 agent 多用 Git Bash,未加引号的反斜杠会被吃掉;
		// 正斜杠在 Git Bash、PowerShell、cmd 引号内都能执行。
		path = strings.ReplaceAll(path, `\`, "/")
		if strings.ContainsAny(path, " \t") {
			return `"` + path + `"`
		}
		return path
	}
	if strings.ContainsAny(path, " \t'\"\\$`&|;<>()*?[]#") {
		return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	}
	return path
}
