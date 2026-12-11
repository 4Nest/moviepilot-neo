// Package notify 提供 MoviePilot-Neo-Go L2 通知中心、1000 容量有界异步队列、
// Telegram Rich HTML 卡片与双向交互、企业微信、AppPush 通用推送及通知模板安全沙箱。
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	// DefaultQueueCapacity 默认有界异步队列容量（复用 NesutoMediaSys 1000 规格）。
	DefaultQueueCapacity = 1000
	// DefaultDrainTimeout 停机默认优雅排空预算（5s）。
	DefaultDrainTimeout = 5 * time.Second
	// DefaultMaxRetries 网络/5xx/429 默认最大重试次数（不含首次尝试）。
	DefaultMaxRetries = 3
	// DefaultBaseRetryDelay 指数退避初始等待时长。
	DefaultBaseRetryDelay = 1 * time.Second
	// DefaultMaxRetryDelay 单次重试等待上限。
	DefaultMaxRetryDelay = 30 * time.Second
)

var (
	// ErrQueueFull 表示异步通知队列已满（非阻塞入队被丢弃）。
	ErrQueueFull = errors.New("通知队列已满")
	// ErrDispatcherClosed 表示分发器正在关闭或已停止接受新消息。
	ErrDispatcherClosed = errors.New("通知分发器已关闭")
	// ErrChannelNotFound 表示目标通知渠道未注册。
	ErrChannelNotFound = errors.New("通知渠道未注册")
)

// HTTPStatusError 表示通知上游返回非 2xx HTTP 状态码（供队列精确区分 4xx/429/5xx 重试策略）。
type HTTPStatusError struct {
	Channel    string
	StatusCode int
	Body       string
	RetryAfter time.Duration
}

func (e *HTTPStatusError) Error() string {
	prefix := "HTTP"
	if e.Channel != "" {
		prefix = fmt.Sprintf("[%s] HTTP", e.Channel)
	}
	if strings.TrimSpace(e.Body) != "" {
		return fmt.Sprintf("%s %d: %s", prefix, e.StatusCode, strings.TrimSpace(e.Body))
	}
	return fmt.Sprintf("%s %d", prefix, e.StatusCode)
}

// ParseRetryAfter 解析 HTTP Retry-After 响应头（兼容纯秒数与 RFC1123 HTTP-Date）。
func ParseRetryAfter(headerVal string, now time.Time) time.Duration {
	v := strings.TrimSpace(headerVal)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil && secs > 0 {
		return time.Duration(math.Ceil(secs * float64(time.Second)))
	}
	if t, err := http.ParseTime(v); err == nil {
		if now.IsZero() {
			now = time.Now()
		}
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// ChannelDriver 定义单个通知渠道的同步发送与原地编辑驱动契约。
type ChannelDriver interface {
	Name() string
	Send(ctx context.Context, msg domain.NotificationMessage) (string, error)
	Edit(ctx context.Context, msg domain.NotificationMessage) error
}

// QueueOptions 配置通知分发队列容量、重试策略与错误回调。
type QueueOptions struct {
	Capacity       int
	MaxRetries     int
	BaseRetryDelay time.Duration
	MaxRetryDelay  time.Duration
	DrainTimeout   time.Duration
	OnError        func(channel string, msg domain.NotificationMessage, err error)
	Logger         *slog.Logger
}

type queuedTask struct {
	msg domain.NotificationMessage
}

// ChannelRegistration 封装通知驱动及其允许接收的业务分类开关（switchs 为空表示接收全部分类）。
type ChannelRegistration struct {
	Driver   ChannelDriver
	Type     string   // telegram | wechat | apppush | webhook ...
	Switches []string // 如 ["资源下载", "整理入库", "订阅"]；为空表示接收全部
}

// Dispatcher 实现 domain.NotificationSender 窄接口、多渠道分发与 1000 容量有界异步重试队列。
type Dispatcher struct {
	opts QueueOptions

	mu             sync.RWMutex
	channels       map[string]ChannelDriver
	channelTypes   map[string]string
	channelSwitchs map[string]map[string]bool
	globalSwitchs  map[string]bool // 显式配置为关闭（false）的分类
	running        bool
	closed         bool
	queue          chan queuedTask
	stopCh         chan struct{}
	doneCh         chan struct{}
	wCancel        context.CancelFunc
}

// 编译期断言 Dispatcher 满足 L0 domain.NotificationSender 窄接口。
var _ domain.NotificationSender = (*Dispatcher)(nil)

// NewDispatcher 创建多渠道通知分发器（默认 1000 容量队列与 5s 停机排空）。
func NewDispatcher(opts QueueOptions) *Dispatcher {
	if opts.Capacity <= 0 {
		opts.Capacity = DefaultQueueCapacity
	}
	if opts.MaxRetries < 0 {
		opts.MaxRetries = 0
	}
	if opts.MaxRetries == 0 && opts.BaseRetryDelay == 0 {
		opts.MaxRetries = DefaultMaxRetries
	}
	if opts.BaseRetryDelay <= 0 {
		opts.BaseRetryDelay = DefaultBaseRetryDelay
	}
	if opts.MaxRetryDelay <= 0 {
		opts.MaxRetryDelay = DefaultMaxRetryDelay
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = DefaultDrainTimeout
	}
	return &Dispatcher{
		opts:           opts,
		channels:       make(map[string]ChannelDriver),
		channelTypes:   make(map[string]string),
		channelSwitchs: make(map[string]map[string]bool),
		globalSwitchs:  make(map[string]bool),
		queue:          make(chan queuedTask, opts.Capacity),
	}
}

// SetLogger 注入消息通知板块结构化日志记录器（由 L4 装配 ScopeNotification）。
func (d *Dispatcher) SetLogger(l *slog.Logger) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.opts.Logger = l
	d.mu.Unlock()
}

func (d *Dispatcher) activeLogger() *slog.Logger {
	d.mu.RLock()
	l := d.opts.Logger
	d.mu.RUnlock()
	return l
}

// Register 注册通知渠道驱动（按小写渠道名索引）。
func (d *Dispatcher) Register(driver ChannelDriver) {
	if driver == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.channels[strings.ToLower(strings.TrimSpace(driver.Name()))] = driver
}

// Unregister 注销指定名称的通知渠道。
func (d *Dispatcher) Unregister(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := strings.ToLower(strings.TrimSpace(name))
	delete(d.channels, key)
	delete(d.channelTypes, key)
	delete(d.channelSwitchs, key)
}

// ReplaceAll 原子替换全部已注册通知渠道（用于配置热更新，零空窗期）。
func (d *Dispatcher) ReplaceAll(drivers []ChannelDriver) {
	regs := make([]ChannelRegistration, 0, len(drivers))
	for _, drv := range drivers {
		if drv != nil {
			regs = append(regs, ChannelRegistration{Driver: drv})
		}
	}
	d.ReplaceAllWithMeta(regs, nil)
}

// ReplaceAllWithMeta 原子替换全部渠道驱动、渠道级 switchs 及全局分类开关（globalDisabled 为 true 表示该分类全局关闭）。
func (d *Dispatcher) ReplaceAllWithMeta(regs []ChannelRegistration, globalDisabled map[string]bool) {
	next := make(map[string]ChannelDriver, len(regs))
	nextTypes := make(map[string]string, len(regs))
	nextSwitches := make(map[string]map[string]bool, len(regs))
	for _, reg := range regs {
		if reg.Driver == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(reg.Driver.Name()))
		if key == "" {
			continue
		}
		next[key] = reg.Driver
		if tp := strings.ToLower(strings.TrimSpace(reg.Type)); tp != "" {
			nextTypes[key] = tp
		}
		if len(reg.Switches) > 0 {
			swSet := make(map[string]bool, len(reg.Switches))
			for _, sw := range reg.Switches {
				if norm := normalizeNotificationCategory(sw); norm != "" {
					swSet[norm] = true
				}
			}
			if len(swSet) > 0 {
				nextSwitches[key] = swSet
			}
		}
	}
	nextGlobal := make(map[string]bool)
	for cat, disabled := range globalDisabled {
		if disabled {
			if norm := normalizeNotificationCategory(cat); norm != "" {
				nextGlobal[norm] = true
			}
		}
	}
	d.mu.Lock()
	d.channels = next
	d.channelTypes = nextTypes
	d.channelSwitchs = nextSwitches
	d.globalSwitchs = nextGlobal
	d.mu.Unlock()
}

// normalizeNotificationCategory 归一化通知分类别名，确保 "整理"/"整理入库"、"下载"/"资源下载" 等完全互通。
func normalizeNotificationCategory(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	switch strings.ToLower(s) {
	case "下载", "资源下载", "download", "downloadadded":
		return "资源下载"
	case "整理", "整理入库", "入库", "organize", "organizesuccess":
		return "整理入库"
	case "订阅", "subscribe", "subscribeadded", "subscribecomplete":
		return "订阅"
	case "站点", "site", "sitemessage":
		return "站点"
	case "媒体服务器", "mediaserver":
		return "媒体服务器"
	case "手动处理", "manual":
		return "手动处理"
	case "插件", "plugin":
		return "插件"
	case "其它", "其他", "other":
		return "其它"
	default:
		return s
	}
}

// Channels 返回已注册渠道名列表。
func (d *Dispatcher) Channels() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]string, 0, len(d.channels))
	for k := range d.channels {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Start 启动后台异步发送 worker（幂等）。
func (d *Dispatcher) Start(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.running {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wCtx, wCancel := context.WithCancel(ctx)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	d.running = true
	d.closed = false
	d.stopCh = stopCh
	d.doneCh = doneCh
	d.wCancel = wCancel

	go d.runWorker(wCtx, stopCh, doneCh)
}

// Close 停止接收新入队消息，并在 ctx 期限内（默认 5s）将已入队消息优雅排空。
func (d *Dispatcher) Close(ctx context.Context) error {
	d.mu.Lock()
	d.closed = true
	if !d.running {
		d.mu.Unlock()
		return nil
	}
	stopCh := d.stopCh
	doneCh := d.doneCh
	wCancel := d.wCancel
	d.running = false
	d.stopCh = nil
	d.doneCh = nil
	d.wCancel = nil
	d.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh == nil {
		if wCancel != nil {
			wCancel()
		}
		return nil
	}

	drainCtx := ctx
	var cancel context.CancelFunc
	if drainCtx == nil {
		drainCtx, cancel = context.WithTimeout(context.Background(), d.opts.DrainTimeout)
		defer cancel()
	} else if _, hasDeadline := drainCtx.Deadline(); !hasDeadline {
		drainCtx, cancel = context.WithTimeout(drainCtx, d.opts.DrainTimeout)
		defer cancel()
	}

	select {
	case <-doneCh:
		if wCancel != nil {
			wCancel()
		}
		return nil
	case <-drainCtx.Done():
		if wCancel != nil {
			wCancel()
		}
		<-doneCh
		return fmt.Errorf("通知队列排空超时，剩余 %d 条: %w", len(d.queue), drainCtx.Err())
	}
}

// QueueLen 返回当前队列中待处理消息数量。
func (d *Dispatcher) QueueLen() int {
	return len(d.queue)
}

// Enqueue 非阻塞将通知压入 1000 容量有界队列；队列满或已关闭时立即返回错误不阻塞主链路。
func (d *Dispatcher) Enqueue(msg domain.NotificationMessage) error {
	d.mu.RLock()
	closed := d.closed
	d.mu.RUnlock()
	if closed {
		return ErrDispatcherClosed
	}
	select {
	case d.queue <- queuedTask{msg: msg}:
		return nil
	default:
		if logger := d.activeLogger(); logger != nil {
			logger.Warn("异步通知队列已满，消息被丢弃",
				"channel", msg.Channel,
				"mtype", msg.MType,
				"title", msg.Title,
				"queue_len", len(d.queue),
				"capacity", cap(d.queue),
				"reason", "queue_full",
			)
		}
		return ErrQueueFull
	}
}

// Send 同步发送通知消息（含 4xx 不重试、网络/5xx/429 退避重试），实现 domain.NotificationSender。
func (d *Dispatcher) Send(ctx context.Context, msg domain.NotificationMessage) (string, error) {
	targets, err := d.resolveTargetsForMessage(msg.Channel, msg.MType)
	if err != nil {
		return "", err
	}
	if len(targets) == 0 {
		return "", nil
	}
	if len(targets) == 1 {
		return d.sendWithRetry(ctx, targets[0], msg)
	}

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		firstID   string
		firstErr  error
		succeeded int
	)
	for _, drv := range targets {
		wg.Add(1)
		go func(driver ChannelDriver) {
			defer wg.Done()
			id, serr := d.sendWithRetry(ctx, driver, msg)
			mu.Lock()
			defer mu.Unlock()
			if serr != nil {
				if firstErr == nil {
					firstErr = serr
				}
				if d.opts.OnError != nil {
					d.opts.OnError(driver.Name(), msg, serr)
				}
				return
			}
			succeeded++
			if firstID == "" && id != "" {
				firstID = id
			}
		}(drv)
	}
	wg.Wait()

	if succeeded == 0 && firstErr != nil {
		return "", firstErr
	}
	return firstID, nil
}

// Edit 原地更新已发送消息（实现 domain.NotificationSender）。
func (d *Dispatcher) Edit(ctx context.Context, msg domain.NotificationMessage) error {
	targets, err := d.resolveTargets(msg.Channel)
	if err != nil {
		return err
	}
	var firstErr error
	for _, drv := range targets {
		if err := d.editWithRetry(ctx, drv, msg); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (d *Dispatcher) resolveTargetsForMessage(channel, mtype string) ([]ChannelDriver, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	normCat := normalizeNotificationCategory(mtype)
	if normCat != "" && d.globalSwitchs[normCat] {
		return nil, nil
	}

	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch != "" {
		if drv, ok := d.channels[ch]; ok {
			if normCat != "" {
				if swSet := d.channelSwitchs[ch]; len(swSet) > 0 && !swSet[normCat] {
					return nil, nil
				}
			}
			return []ChannelDriver{drv}, nil
		}
		// 按渠道名称未命中时，回退按渠道类型（如 "telegram"）匹配所有已启用且允许该业务开关的同类型渠道
		names := make([]string, 0)
		matchedByType := false
		for k, tp := range d.channelTypes {
			if strings.EqualFold(strings.TrimSpace(tp), ch) {
				matchedByType = true
				names = append(names, k)
			}
		}
		if matchedByType {
			sort.Strings(names)
			out := make([]ChannelDriver, 0, len(names))
			for _, k := range names {
				if normCat != "" {
					if swSet := d.channelSwitchs[k]; len(swSet) > 0 && !swSet[normCat] {
						continue
					}
				}
				if drv, ok := d.channels[k]; ok {
					out = append(out, drv)
				}
			}
			return out, nil
		}
		return nil, fmt.Errorf("%w: %s", ErrChannelNotFound, channel)
	}
	if len(d.channels) == 0 {
		return nil, ErrChannelNotFound
	}
	names := make([]string, 0, len(d.channels))
	for k := range d.channels {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]ChannelDriver, 0, len(names))
	for _, k := range names {
		if normCat != "" {
			if swSet := d.channelSwitchs[k]; len(swSet) > 0 && !swSet[normCat] {
				continue
			}
		}
		out = append(out, d.channels[k])
	}
	return out, nil
}

func (d *Dispatcher) resolveTargets(channel string) ([]ChannelDriver, error) {
	return d.resolveTargetsForMessage(channel, "")
}

func (d *Dispatcher) runWorker(ctx context.Context, stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)

	for {
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			// 停机优雅排空：清空队列中全部存量消息，直至队空或上层 drainCtx 超时取消 ctx
			for {
				select {
				case <-ctx.Done():
					return
				case task := <-d.queue:
					d.processQueuedTask(ctx, task)
				default:
					return
				}
			}
		case task := <-d.queue:
			d.processQueuedTask(ctx, task)
		}
	}
}

func (d *Dispatcher) processQueuedTask(ctx context.Context, task queuedTask) {
	if _, err := d.Send(ctx, task.msg); err != nil && d.opts.OnError != nil {
		d.opts.OnError(task.msg.Channel, task.msg, err)
	}
}

func (d *Dispatcher) sendWithRetry(ctx context.Context, driver ChannelDriver, msg domain.NotificationMessage) (string, error) {
	startAt := time.Now()
	logger := d.activeLogger()
	var lastErr error
	for attempt := 0; attempt <= d.opts.MaxRetries; attempt++ {
		id, err := driver.Send(ctx, msg)
		if err == nil {
			if logger != nil {
				logger.InfoContext(ctx, fmt.Sprintf("通知发送成功[%s]：%s", driver.Name(), msg.Title),
					"channel", driver.Name(),
					"mtype", msg.MType,
					"title", msg.Title,
					"attempts", attempt+1,
					"span_ms", time.Since(startAt).Milliseconds(),
				)
			}
			return id, nil
		}
		lastErr = err
		retry, wait := d.classifyRetry(err, attempt)
		if !retry || attempt >= d.opts.MaxRetries {
			if logger != nil {
				logger.ErrorContext(ctx, fmt.Sprintf("通知发送失败[%s]：%s", driver.Name(), msg.Title),
					"channel", driver.Name(),
					"mtype", msg.MType,
					"title", msg.Title,
					"attempts", attempt+1,
					"span_ms", time.Since(startAt).Milliseconds(),
					"error", err.Error(),
				)
			}
			return "", err
		}
		if logger != nil {
			logger.WarnContext(ctx, fmt.Sprintf("通知渠道[%s]发送异常，准备重试（第 %d 次）", driver.Name(), attempt+1),
				"channel", driver.Name(),
				"title", msg.Title,
				"attempt", attempt+1,
				"retry_in_ms", wait.Milliseconds(),
				"error", err.Error(),
			)
		}
		if err := sleepWithContext(ctx, wait); err != nil {
			return "", err
		}
	}
	return "", lastErr
}

func (d *Dispatcher) editWithRetry(ctx context.Context, driver ChannelDriver, msg domain.NotificationMessage) error {
	startAt := time.Now()
	logger := d.activeLogger()
	var lastErr error
	for attempt := 0; attempt <= d.opts.MaxRetries; attempt++ {
		err := driver.Edit(ctx, msg)
		if err == nil {
			if logger != nil {
				logger.DebugContext(ctx, fmt.Sprintf("通知消息原地更新成功[%s]", driver.Name()),
					"channel", driver.Name(), "title", msg.Title, "span_ms", time.Since(startAt).Milliseconds())
			}
			return nil
		}
		lastErr = err
		retry, wait := d.classifyRetry(err, attempt)
		if !retry || attempt >= d.opts.MaxRetries {
			if logger != nil {
				logger.WarnContext(ctx, fmt.Sprintf("通知消息原地更新失败[%s]：%s", driver.Name(), msg.Title),
					"channel", driver.Name(), "title", msg.Title, "attempts", attempt+1,
					"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
			}
			return err
		}
		if err := sleepWithContext(ctx, wait); err != nil {
			return err
		}
	}
	return lastErr
}

// classifyRetry 按铁律判定：4xx（除 429）绝不重试；429 严格尊重 Retry-After；网络错误与 5xx 指数退避重试。
func (d *Dispatcher) classifyRetry(err error, attempt int) (bool, time.Duration) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, 0
	}

	backoff := d.opts.BaseRetryDelay * time.Duration(1<<min(attempt, 6))
	if backoff > d.opts.MaxRetryDelay {
		backoff = d.opts.MaxRetryDelay
	}

	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		switch {
		case statusErr.StatusCode == http.StatusTooManyRequests:
			wait := statusErr.RetryAfter
			if wait <= 0 {
				wait = backoff
			}
			if wait > d.opts.MaxRetryDelay {
				wait = d.opts.MaxRetryDelay
			}
			return true, wait
		case statusErr.StatusCode >= 400 && statusErr.StatusCode < 500:
			// 4xx 客户端错误绝不重试
			return false, 0
		case statusErr.StatusCode >= 500:
			return true, backoff
		default:
			return false, 0
		}
	}
	// 非 HTTP 状态类错误（如连接重置、超时、DNS 抖动）执行退避重试
	return true, backoff
}

func sleepWithContext(ctx context.Context, wait time.Duration) error {
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
