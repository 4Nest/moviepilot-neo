package pluginhost

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"time"
)

// pluginRuntime 抽象单个插件实例的底层运行时（一期仅实现 binaryRuntime；二期可扩展 Starlark 与 Remote Sidecar 而不返工）。
type pluginRuntime interface {
	Kind() string
	PID() int
	PGID() int
	Client() *http.Client
	Transport() http.RoundTripper
	SocketPath() string
	Token() string
	Stop(ctx context.Context, stopTimeout time.Duration, waitCh chan error)
	Kill()
	CloseStdin()
}

// binaryRuntime 是一期 runtime: binary 的进程隔离运行时实现（UDS + StdinPipe 保活 + 独立进程组）。
type binaryRuntime struct {
	cmd        *exec.Cmd
	stdinPipe  io.WriteCloser
	socketPath string
	token      string
	client     *http.Client
	transport  *http.Transport
	pid        int
	pgid       int
}

func (b *binaryRuntime) Kind() string { return "binary" }

func (b *binaryRuntime) PID() int {
	if b == nil {
		return 0
	}
	return b.pid
}

func (b *binaryRuntime) PGID() int {
	if b == nil {
		return 0
	}
	return b.pgid
}

func (b *binaryRuntime) Client() *http.Client {
	if b == nil {
		return nil
	}
	return b.client
}

func (b *binaryRuntime) Transport() http.RoundTripper {
	if b == nil {
		return nil
	}
	return b.transport
}

func (b *binaryRuntime) SocketPath() string {
	if b == nil {
		return ""
	}
	return b.socketPath
}

func (b *binaryRuntime) Token() string {
	if b == nil {
		return ""
	}
	return b.token
}

func (b *binaryRuntime) CloseStdin() {
	if b != nil && b.stdinPipe != nil {
		_ = b.stdinPipe.Close()
		b.stdinPipe = nil
	}
}

func (b *binaryRuntime) Kill() {
	if b == nil {
		return
	}
	b.CloseStdin()
	if b.cmd != nil {
		killProcessGroup(b.cmd)
	}
}

func (b *binaryRuntime) Stop(_ context.Context, stopTimeout time.Duration, waitCh chan error) {
	if b == nil {
		return
	}
	if b.client != nil && b.token != "" {
		stopCtx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		_ = callPluginJSON(stopCtx, b.client, b.token, http.MethodPost, "/_internal/stop", nil, nil)
		cancel()
		b.client.CloseIdleConnections()
	}
	b.CloseStdin()
	if b.cmd != nil {
		terminateProcessGroup(b.cmd)
		if waitCh != nil {
			select {
			case <-waitCh:
			case <-time.After(stopTimeout):
				killProcessGroup(b.cmd)
				<-waitCh
			}
		}
	}
}
