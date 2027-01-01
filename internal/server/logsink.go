package server

import (
	"io"
	"os"
	"sync"
)

// detachedServeEnv 由 `mockit serve --detach` 中间进程注入,标识这个 serve
// 是 MCP 拉起的(stderr 接在 logs/spawn.log 上)。手动终端运行不带它。
const detachedServeEnv = "MOCKIT_SERVE_DETACHED"

// detachedServe 报告当前 serve 是否由 MCP 中间进程拉起。
func detachedServe() bool {
	return os.Getenv(detachedServeEnv) == "1"
}

// serveLogSink 是 serve 日志的出口:serve.log 恒写;stderr 是否写可切换。
//
// 手动在终端运行 mockit serve 时,stderr 一直照写,用户能直接看到日志。
// MCP 经中间进程拉起时,stderr 被接到 logs/spawn.log:启动失败的原因必须
// 继续落进去,所以就绪(实例锁写好)前保持双写;就绪后调用 QuietStderr,
// 之后请求日志只进 serve.log,spawn.log 不再无限增长。
type serveLogSink struct {
	mu     sync.Mutex
	stderr io.Writer
	file   io.Writer
	quiet  bool
}

// newServeLogSink 建日志出口,初始双写 stderr 与 file。
func newServeLogSink(stderr, file io.Writer) *serveLogSink {
	return &serveLogSink{stderr: stderr, file: file}
}

// Write 满足 io.Writer;log.Logger 只在单 goroutine 串行调用时不需要锁,
// 但就绪切换可能与其他写并发,这里统一加锁保证 race 检查下也合法。
func (s *serveLogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	quiet := s.quiet
	s.mu.Unlock()
	if quiet {
		return s.file.Write(p)
	}
	n, err := s.file.Write(p)
	if err != nil {
		return n, err
	}
	if _, serr := s.stderr.Write(p); serr != nil && err == nil {
		err = serr
	}
	return n, err
}

// QuietStderr 之后不再写 stderr(serve.log 继续写)。
func (s *serveLogSink) QuietStderr() {
	s.mu.Lock()
	s.quiet = true
	s.mu.Unlock()
}
