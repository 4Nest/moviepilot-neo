package scheduler

import (
	"fmt"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// 11 项内置核心定时任务唯一 ID 常量。
const (
	JobCookieCloud          = "cookiecloud"
	JobNewSubscribeSearch   = "new_subscribe_search"
	JobSubscribeTMDB        = "subscribe_tmdb"
	JobWordsSync            = "words_sync"
	JobSubscribeSearch      = "subscribe_search"
	JobSubscribeRefresh     = "subscribe_refresh"
	JobTransfer             = "transfer"
	JobDataCleanup          = "data_cleanup"
	JobUserAuth             = "user_auth"
	JobSiteDataRefresh      = "sitedata_refresh"
	JobStrmAuditAndLifeSync = "strm_audit_and_life_event"
)

// BuiltinJobSpec 描述一项内置核心定时任务的默认规格。
type BuiltinJobSpec struct {
	ID              string
	Name            string
	Provider        string
	LogScope        string
	DefaultCron     string
	DefaultInterval time.Duration
	InitialDelay    time.Duration
}

// BuiltinJobSpecs 返回全部 11 项内置核心定时任务的默认定义列表。
func BuiltinJobSpecs() []BuiltinJobSpec {
	return []BuiltinJobSpec{
		{
			ID:              JobCookieCloud,
			Name:            "同步CookieCloud站点",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSearch,
			DefaultInterval: 30 * time.Minute,
			InitialDelay:    5 * time.Minute,
		},
		{
			ID:              JobNewSubscribeSearch,
			Name:            "新增订阅搜索",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSubscribe,
			DefaultInterval: 5 * time.Minute,
		},
		{
			ID:              JobSubscribeTMDB,
			Name:            "订阅元数据更新",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSubscribe,
			DefaultInterval: 6 * time.Hour,
		},
		{
			ID:              JobWordsSync,
			Name:            "词表远程同步",
			Provider:        "[系统]",
			LogScope:        domain.ScopeMetadata,
			DefaultInterval: 6 * time.Hour,
		},
		{
			ID:              JobSubscribeSearch,
			Name:            "订阅搜索补全",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSubscribe,
			DefaultInterval: 24 * time.Hour,
		},
		{
			ID:              JobSubscribeRefresh,
			Name:            "订阅刷新",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSubscribe,
			DefaultInterval: 30 * time.Minute,
		},
		{
			ID:              JobTransfer,
			Name:            "下载文件整理",
			Provider:        "[系统]",
			LogScope:        domain.ScopeTransfer,
			DefaultInterval: 5 * time.Minute,
		},
		{
			ID:          JobDataCleanup,
			Name:        "数据表清理",
			Provider:    "[系统]",
			LogScope:    domain.ScopeSystem,
			DefaultCron: "30 3 * * *",
		},
		{
			ID:              JobUserAuth,
			Name:            "用户认证检查",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSystem,
			DefaultInterval: 10 * time.Minute,
		},
		{
			ID:              JobSiteDataRefresh,
			Name:            "站点数据刷新",
			Provider:        "[系统]",
			LogScope:        domain.ScopeSearch,
			DefaultInterval: 6 * time.Hour,
		},
		{
			ID:              JobStrmAuditAndLifeSync,
			Name:            "STRM审计与云盘增量同步",
			Provider:        "[系统]",
			LogScope:        domain.ScopeCloud115,
			DefaultInterval: 15 * time.Minute,
		},
	}
}

// BuiltinOverride 允许 L4 装配层按用户系统配置覆写某项内置任务的触发器或禁用状态。
type BuiltinOverride struct {
	Disabled bool
	Trigger  Trigger
	Name     string
}

// RegisterBuiltins 根据 L4 传入的业务处理函数映射与可选配置覆写，批量注册全部内置核心任务。
// 仅注册 handlers 中非 nil 的任务（允许按模块渐进装配）。
func (s *Scheduler) RegisterBuiltins(handlers map[string]JobFunc, overrides map[string]BuiltinOverride) error {
	for _, spec := range BuiltinJobSpecs() {
		ov := overrides[spec.ID]
		if ov.Disabled {
			continue
		}
		fn := handlers[spec.ID]
		if fn == nil {
			continue
		}
		trigger := ov.Trigger
		if trigger == nil {
			var err error
			if spec.DefaultCron != "" {
				trigger, err = ParseCron(spec.DefaultCron, s.location)
			} else {
				trigger, err = NewIntervalTrigger(spec.DefaultInterval, spec.InitialDelay)
			}
			if err != nil {
				return fmt.Errorf("构建内置任务 %s 默认触发器失败: %w", spec.ID, err)
			}
		}
		name := spec.Name
		if ov.Name != "" {
			name = ov.Name
		}
		if err := s.Register(JobConfig{
			ID:       spec.ID,
			Name:     name,
			Provider: spec.Provider,
			LogScope: spec.LogScope,
			Trigger:  trigger,
			Fn:       fn,
		}); err != nil {
			return err
		}
	}
	return nil
}
