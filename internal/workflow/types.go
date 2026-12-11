// Package workflow 实现 MoviePilot-Neo-Go L3 层的 DAG 工作流引擎、受限 AST 条件求值、
// 增量追新基线、15 个内置业务动作节点与零副作用模拟推演沙盒。
// 本包仅依赖标准库、go.mod 已有依赖及 L0 internal/domain，严禁导入 chain / scheduler。
package workflow

import (
	"encoding/json"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// Workflow 100% 兼容存量数据库 workflow 表及前端画布 JSON 契约，并无损保留未知字段。
type Workflow struct {
	ID              int64                      `json:"id,omitempty"`
	Name            string                     `json:"name,omitempty"`
	Description     string                     `json:"description,omitempty"`
	Timer           string                     `json:"timer,omitempty"`
	TriggerType     string                     `json:"trigger_type,omitempty"`
	EventType       string                     `json:"event_type,omitempty"`
	EventConditions map[string]any             `json:"event_conditions,omitempty"`
	State           string                     `json:"state,omitempty"`
	CurrentAction   string                     `json:"current_action,omitempty"`
	Result          string                     `json:"result,omitempty"`
	RunCount        int                        `json:"run_count,omitempty"`
	Actions         []Action                   `json:"actions,omitempty"`
	Flows           []ActionFlow               `json:"flows,omitempty"`
	Context         *ActionContext             `json:"context,omitempty"`
	ExecutionConfig *ExecutionConfig           `json:"execution_config,omitempty"`
	ExecutionState  *ExecutionState            `json:"execution_state,omitempty"`
	AddTime         string                     `json:"add_time,omitempty"`
	LastTime        string                     `json:"last_time,omitempty"`
	Extra           map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 反序列化 Workflow 并保留所有未定义扩展字段（兼容存量 Python 迁移工作流异形 JSON 形态）。
func (w *Workflow) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Workflow
	out.ID, _ = decodeFlexInt64(raw["id"])
	out.Name = decodeFlexString(raw["name"])
	out.Description = decodeFlexString(raw["description"])
	out.Timer = decodeFlexString(raw["timer"])
	out.TriggerType = decodeFlexString(raw["trigger_type"])
	out.EventType = decodeFlexString(raw["event_type"])
	out.EventConditions = decodeFlexMap(raw["event_conditions"])
	out.State = decodeFlexString(raw["state"])
	out.CurrentAction = decodeFlexString(raw["current_action"])
	out.Result = decodeFlexString(raw["result"])
	out.RunCount, _ = decodeFlexInt(raw["run_count"])
	out.AddTime = decodeFlexString(raw["add_time"])
	out.LastTime = decodeFlexString(raw["last_time"])

	actions, err := decodeFlexActions(raw["actions"])
	if err != nil {
		return err
	}
	out.Actions = actions

	flows, err := decodeFlexFlows(raw["flows"])
	if err != nil {
		return err
	}
	out.Flows = flows

	if rawCtx, ok := raw["context"]; ok && isJSONObject(rawCtx) {
		var ac ActionContext
		if err := json.Unmarshal(rawCtx, &ac); err != nil {
			return err
		}
		out.Context = &ac
	}
	if rawCfg, ok := raw["execution_config"]; ok && isJSONObject(rawCfg) {
		var cfg ExecutionConfig
		if err := json.Unmarshal(rawCfg, &cfg); err != nil {
			return err
		}
		out.ExecutionConfig = &cfg
	}
	if rawState, ok := raw["execution_state"]; ok && isJSONObject(rawState) {
		var st ExecutionState
		if err := json.Unmarshal(rawState, &st); err != nil {
			return err
		}
		out.ExecutionState = &st
	}

	known := map[string]struct{}{
		"id": {}, "name": {}, "description": {}, "timer": {}, "trigger_type": {},
		"event_type": {}, "event_conditions": {}, "state": {}, "current_action": {},
		"result": {}, "run_count": {}, "actions": {}, "flows": {}, "context": {},
		"execution_config": {}, "execution_state": {}, "add_time": {}, "last_time": {},
	}
	out.Extra = extractUnknownFields(raw, known)
	*w = out
	return nil
}

// MarshalJSON 序列化 Workflow 并回写所有未定义扩展字段。
func (w Workflow) MarshalJSON() ([]byte, error) {
	type alias Workflow
	return marshalWithExtra(alias(w), w.Extra)
}

// MergeCanvasUpdate 保存画布更新时安全合并配置，严禁覆盖既有的 execution_state 与运行期上下文。
func MergeCanvasUpdate(existing, incoming *Workflow) *Workflow {
	if existing == nil && incoming == nil {
		return &Workflow{}
	}
	if existing == nil {
		cp := cloneViaJSON(incoming)
		// 新建画布时确保不接收外部伪造的 execution_state 覆盖
		if cp.ExecutionState == nil {
			cp.ExecutionState = &ExecutionState{}
		}
		return cp
	}
	merged := cloneViaJSON(existing)
	if incoming == nil {
		return merged
	}
	if incoming.Name != "" {
		merged.Name = incoming.Name
	}
	merged.Description = incoming.Description
	merged.Timer = incoming.Timer
	if incoming.TriggerType != "" {
		merged.TriggerType = incoming.TriggerType
	}
	merged.EventType = incoming.EventType
	if incoming.EventConditions != nil {
		merged.EventConditions = deepCloneMap(incoming.EventConditions)
	}
	if incoming.Actions != nil {
		merged.Actions = cloneSlice(incoming.Actions)
	}
	if incoming.Flows != nil {
		merged.Flows = cloneSlice(incoming.Flows)
	}
	if incoming.ExecutionConfig != nil {
		merged.ExecutionConfig = cloneViaJSON(incoming.ExecutionConfig)
	}
	if len(incoming.Extra) > 0 {
		if merged.Extra == nil {
			merged.Extra = make(map[string]json.RawMessage, len(incoming.Extra))
		}
		for k, v := range incoming.Extra {
			merged.Extra[k] = append(json.RawMessage(nil), v...)
		}
	}
	// 铁律：严禁覆盖 existing.ExecutionState、Context、CurrentAction、RunCount、LastTime
	merged.ExecutionState = existing.ExecutionState
	merged.Context = existing.Context
	merged.CurrentAction = existing.CurrentAction
	merged.RunCount = existing.RunCount
	merged.LastTime = existing.LastTime
	return merged
}

// RetryConfig 定义单个动作节点的失败重试配置。
type RetryConfig struct {
	MaxAttempts int                        `json:"max_attempts,omitempty"`
	Interval    float64                    `json:"interval,omitempty"`
	Backoff     float64                    `json:"backoff,omitempty"`
	Extra       map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 反序列化 RetryConfig 并保留未知字段（兼容数字、字符串及空数组形态）。
func (r *RetryConfig) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || isJSONArray(data) {
		return nil
	}
	if !isJSONObject(data) {
		if n, ok := decodeFlexInt(data); ok {
			*r = RetryConfig{MaxAttempts: n}
		}
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out RetryConfig
	out.MaxAttempts, _ = decodeFlexInt(raw["max_attempts"])
	out.Interval, _ = decodeFlexFloat(raw["interval"])
	out.Backoff, _ = decodeFlexFloat(raw["backoff"])
	out.Extra = extractUnknownFields(raw, map[string]struct{}{
		"max_attempts": {}, "interval": {}, "backoff": {},
	})
	*r = out
	return nil
}

// MarshalJSON 序列化 RetryConfig 并回写未知字段。
func (r RetryConfig) MarshalJSON() ([]byte, error) {
	type alias RetryConfig
	return marshalWithExtra(alias(r), r.Extra)
}

// Action 表示工作流 DAG 中的单个节点定义，100% 兼容存量字段与未知顶层扩展字段。
type Action struct {
	ID             string                     `json:"id,omitempty"`
	Type           string                     `json:"type,omitempty"`
	Name           string                     `json:"name,omitempty"`
	Description    string                     `json:"description,omitempty"`
	Position       map[string]any             `json:"position,omitempty"`
	Data           map[string]any             `json:"data,omitempty"`
	Inputs         any                        `json:"inputs,omitempty"`  // []string 或多行 string
	Outputs        any                        `json:"outputs,omitempty"` // map[string]any 或 []any
	JoinPolicy     string                     `json:"join_policy,omitempty"`
	FailPolicy     string                     `json:"fail_policy,omitempty"`
	BranchPolicy   string                     `json:"branch_policy,omitempty"`
	ConcurrencyKey string                     `json:"concurrency_key,omitempty"`
	Timeout        int                        `json:"timeout,omitempty"`
	Retry          *RetryConfig               `json:"retry,omitempty"`
	Loop           bool                       `json:"loop,omitempty"`
	LoopInterval   int                        `json:"loop_interval,omitempty"`
	Extra          map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 反序列化 Action 并无损保留未知字段（兼容 retry 数字/字符串、data 空数组等存量形态）。
func (a *Action) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Action
	out.ID = decodeFlexString(raw["id"])
	out.Type = decodeFlexString(raw["type"])
	out.Name = decodeFlexString(raw["name"])
	out.Description = decodeFlexString(raw["description"])
	out.Position = decodeFlexMap(raw["position"])
	out.Data = decodeFlexMap(raw["data"])
	out.Inputs = decodeCompatAny(raw["inputs"])
	out.Outputs = decodeCompatAny(raw["outputs"])
	out.JoinPolicy = decodeFlexString(raw["join_policy"])
	out.FailPolicy = decodeFlexString(raw["fail_policy"])
	out.BranchPolicy = decodeFlexString(raw["branch_policy"])
	out.ConcurrencyKey = decodeFlexString(raw["concurrency_key"])
	out.Timeout, _ = decodeFlexInt(raw["timeout"])
	out.Loop, _ = decodeFlexBool(raw["loop"])
	out.LoopInterval, _ = decodeFlexInt(raw["loop_interval"])

	if rawRetry, ok := raw["retry"]; ok && !isJSONNullOrEmpty(rawRetry) && !isJSONArray(rawRetry) {
		var rc RetryConfig
		if err := json.Unmarshal(rawRetry, &rc); err == nil {
			if isJSONObject(rawRetry) || rc.MaxAttempts > 0 || rc.Interval > 0 || rc.Backoff > 0 || len(rc.Extra) > 0 {
				out.Retry = &rc
			}
		}
	}

	known := map[string]struct{}{
		"id": {}, "type": {}, "name": {}, "description": {}, "position": {},
		"data": {}, "inputs": {}, "outputs": {}, "join_policy": {}, "fail_policy": {},
		"branch_policy": {}, "concurrency_key": {}, "timeout": {}, "retry": {},
		"loop": {}, "loop_interval": {},
	}
	out.Extra = extractUnknownFields(raw, known)
	*a = out
	return nil
}

// MarshalJSON 序列化 Action 并回写未知字段。
func (a Action) MarshalJSON() ([]byte, error) {
	type alias Action
	return marshalWithExtra(alias(a), a.Extra)
}

// ActionFlow 表示工作流 DAG 中的一条有向边，无损保留未知字段。
type ActionFlow struct {
	ID           string                     `json:"id,omitempty"`
	Source       string                     `json:"source,omitempty"`
	Target       string                     `json:"target,omitempty"`
	Animated     *bool                      `json:"animated,omitempty"`
	Data         map[string]any             `json:"data,omitempty"`
	Condition    string                     `json:"condition,omitempty"`
	JoinPolicy   string                     `json:"join_policy,omitempty"`
	BranchPolicy string                     `json:"branch_policy,omitempty"`
	Extra        map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 反序列化 ActionFlow 并无损保留未知字段（兼容 animated 数字、data 空数组等存量形态）。
func (f *ActionFlow) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ActionFlow
	out.ID = decodeFlexString(raw["id"])
	out.Source = decodeFlexString(raw["source"])
	out.Target = decodeFlexString(raw["target"])
	out.Animated = decodeFlexBoolPtr(raw["animated"])
	out.Data = decodeFlexMap(raw["data"])
	out.Condition = decodeFlexString(raw["condition"])
	out.JoinPolicy = decodeFlexString(raw["join_policy"])
	out.BranchPolicy = decodeFlexString(raw["branch_policy"])
	known := map[string]struct{}{
		"id": {}, "source": {}, "target": {}, "animated": {}, "data": {},
		"condition": {}, "join_policy": {}, "branch_policy": {},
	}
	out.Extra = extractUnknownFields(raw, known)
	*f = out
	return nil
}

// MarshalJSON 序列化 ActionFlow 并回写未知字段。
func (f ActionFlow) MarshalJSON() ([]byte, error) {
	type alias ActionFlow
	return marshalWithExtra(alias(f), f.Extra)
}

// ExecutionConfig 表示工作流全局执行配置，无损保留未知字段。
type ExecutionConfig struct {
	MaxWorkers int                        `json:"max_workers,omitempty"`
	Extra      map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 反序列化 ExecutionConfig 并保留未知字段。
func (c *ExecutionConfig) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || !isJSONObject(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ExecutionConfig
	out.MaxWorkers, _ = decodeFlexInt(raw["max_workers"])
	out.Extra = extractUnknownFields(raw, map[string]struct{}{"max_workers": {}})
	*c = out
	return nil
}

// MarshalJSON 序列化 ExecutionConfig 并回写未知字段。
func (c ExecutionConfig) MarshalJSON() ([]byte, error) {
	type alias ExecutionConfig
	return marshalWithExtra(alias(c), c.Extra)
}

// NodeExecutionMeta 记录单个节点的结构化执行元数据。
type NodeExecutionMeta struct {
	State      string                     `json:"state,omitempty"`
	Attempt    int                        `json:"attempt,omitempty"`
	StartedAt  string                     `json:"started_at,omitempty"`
	FinishedAt string                     `json:"finished_at,omitempty"`
	Message    string                     `json:"message,omitempty"`
	Extra      map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 反序列化 NodeExecutionMeta 并保留未知字段。
func (m *NodeExecutionMeta) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || !isJSONObject(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out NodeExecutionMeta
	out.State = decodeFlexString(raw["state"])
	out.Attempt, _ = decodeFlexInt(raw["attempt"])
	out.StartedAt = decodeFlexString(raw["started_at"])
	out.FinishedAt = decodeFlexString(raw["finished_at"])
	out.Message = decodeFlexString(raw["message"])
	out.Extra = extractUnknownFields(raw, map[string]struct{}{
		"state": {}, "attempt": {}, "started_at": {}, "finished_at": {}, "message": {},
	})
	*m = out
	return nil
}

// MarshalJSON 序列化 NodeExecutionMeta 并回写未知字段。
func (m NodeExecutionMeta) MarshalJSON() ([]byte, error) {
	type alias NodeExecutionMeta
	return marshalWithExtra(alias(m), m.Extra)
}

// ExecutionState 表示可持久化的结构化执行状态（含增量去重基线与动作缓存），无损保留未知字段。
type ExecutionState struct {
	Version     int                           `json:"version,omitempty"`
	Nodes       map[string]*NodeExecutionMeta `json:"nodes,omitempty"`
	Outputs     map[string]map[string]any     `json:"outputs,omitempty"`
	Errors      map[string]string             `json:"errors,omitempty"`
	Runtime     map[string]any                `json:"runtime,omitempty"`
	Incremental map[string]*IncrementalState  `json:"incremental,omitempty"`
	ActionCache map[string][]string           `json:"action_cache,omitempty"`
	Extra       map[string]json.RawMessage    `json:"-"`
}

// UnmarshalJSON 反序列化 ExecutionState 并保留未知字段（兼容存量 Python outputs/errors/incremental/action_cache 异形值）。
func (s *ExecutionState) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || !isJSONObject(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ExecutionState
	out.Version, _ = decodeFlexInt(raw["version"])
	if rawNodes, ok := raw["nodes"]; ok && isJSONObject(rawNodes) {
		var nm map[string]json.RawMessage
		if json.Unmarshal(rawNodes, &nm) == nil {
			out.Nodes = make(map[string]*NodeExecutionMeta, len(nm))
			for k, v := range nm {
				if isJSONObject(v) {
					var meta NodeExecutionMeta
					if json.Unmarshal(v, &meta) == nil {
						out.Nodes[k] = &meta
					}
				}
			}
		}
	}
	out.Outputs = decodeFlexNodeOutputs(raw["outputs"])
	out.Errors = decodeFlexStringMap(raw["errors"])
	out.Runtime = decodeFlexMap(raw["runtime"])
	if rawInc, ok := raw["incremental"]; ok && isJSONObject(rawInc) {
		var im map[string]json.RawMessage
		if json.Unmarshal(rawInc, &im) == nil {
			out.Incremental = make(map[string]*IncrementalState, len(im))
			for k, v := range im {
				if isJSONObject(v) {
					var inc IncrementalState
					if json.Unmarshal(v, &inc) == nil {
						out.Incremental[k] = &inc
					}
				}
			}
		}
	}
	out.ActionCache = decodeFlexActionCache(raw["action_cache"])
	out.Extra = extractUnknownFields(raw, map[string]struct{}{
		"version": {}, "nodes": {}, "outputs": {}, "errors": {}, "runtime": {},
		"incremental": {}, "action_cache": {},
	})
	*s = out
	return nil
}

// MarshalJSON 序列化 ExecutionState 并回写未知字段。
func (s ExecutionState) MarshalJSON() ([]byte, error) {
	type alias ExecutionState
	return marshalWithExtra(alias(s), s.Extra)
}

// TorrentContext 封装单条候选种子的词法识别、媒体信息、种子信息及过滤裁决轨迹。
type TorrentContext struct {
	MetaInfo       *domain.ParsedMedia    `json:"meta_info,omitempty"`
	MediaInfo      *domain.MediaInfo      `json:"media_info,omitempty"`
	TorrentInfo    *domain.TorrentInfo    `json:"torrent_info,omitempty"`
	FilterDecision *domain.FilterDecision `json:"filter_decision,omitempty"`
}

// UnmarshalJSON 兼容解码存量 Python Context 对象（含 MediaInfo.genres 对象数组、TorrentInfo.size 浮点等）。
func (t *TorrentContext) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || !isJSONObject(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out TorrentContext
	if v, ok := raw["meta_info"]; ok && isJSONObject(v) {
		if pm, err := decodeCompatParsedMedia(v); err == nil {
			out.MetaInfo = pm
		}
	}
	if v, ok := raw["media_info"]; ok && isJSONObject(v) {
		if mi, err := decodeCompatMediaInfo(v); err == nil {
			out.MediaInfo = mi
		}
	}
	if v, ok := raw["torrent_info"]; ok && isJSONObject(v) {
		if ti, err := decodeCompatTorrentInfo(v); err == nil {
			out.TorrentInfo = ti
		}
	}
	if v, ok := raw["filter_decision"]; ok && isJSONObject(v) {
		var fd domain.FilterDecision
		if json.Unmarshal(v, &fd) == nil {
			out.FilterDecision = &fd
		}
	}
	*t = out
	return nil
}

// FileItem 表示工作流处理的文件条目（本地或云端存储）。
type FileItem struct {
	Storage   string `json:"storage,omitempty"`
	Type      string `json:"type,omitempty"` // file | dir
	Path      string `json:"path,omitempty"`
	Name      string `json:"name,omitempty"`
	Basename  string `json:"basename,omitempty"`
	Extension string `json:"extension,omitempty"`
	Size      int64  `json:"size,omitempty"`
	FileID    string `json:"fileid,omitempty"`
	PickCode  string `json:"pickcode,omitempty"`
}

// DownloadTask 表示工作流上下文中流转的下载任务项。
type DownloadTask struct {
	DownloadID string `json:"download_id,omitempty"`
	Downloader string `json:"downloader,omitempty"`
	Path       string `json:"path,omitempty"`
	Title      string `json:"title,omitempty"`
	Completed  bool   `json:"completed,omitempty"`
	Progress   float64 `json:"progress,omitempty"`
}

// SiteItem 表示工作流上下文中的站点摘要（绝不含敏感凭据）。
type SiteItem struct {
	ID       int64  `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Domain   string `json:"domain,omitempty"`
	IsActive bool   `json:"is_active,omitempty"`
}

// SubscribeItem 表示工作流上下文中的订阅条目摘要。
type SubscribeItem struct {
	ID     int64            `json:"id,omitempty"`
	Name   string           `json:"name,omitempty"`
	Year   string           `json:"year,omitempty"`
	Type   domain.MediaType `json:"type,omitempty"`
	Season *int             `json:"season,omitempty"`
	TMDBID int              `json:"tmdbid,omitempty"`
	State  string           `json:"state,omitempty"`
}

// ActionExecution 记录单步动作的执行历史摘要。
type ActionExecution struct {
	Action  string `json:"action,omitempty"`
	Result  bool   `json:"result"`
	Message string `json:"message,omitempty"`
}

// ActionContext 表示工作流运行期通用上下文，100% 兼容存量字段与分区字段，无损保留未知字段。
type ActionContext struct {
	Content         string                     `json:"content,omitempty"`
	Torrents        []TorrentContext           `json:"torrents,omitempty"`
	Medias          []domain.MediaInfo         `json:"medias,omitempty"`
	FileItems       []FileItem                 `json:"fileitems,omitempty"`
	Downloads       []DownloadTask             `json:"downloads,omitempty"`
	Sites           []SiteItem                 `json:"sites,omitempty"`
	Subscribes      []SubscribeItem            `json:"subscribes,omitempty"`
	WorkflowContext map[string]any             `json:"workflow_context,omitempty"`
	NodeOutputs     map[string]map[string]any  `json:"node_outputs,omitempty"`
	RuntimeState    map[string]any             `json:"runtime_state,omitempty"`
	Artifacts       map[string]any             `json:"artifacts,omitempty"`
	ExecuteHistory  []ActionExecution          `json:"execute_history,omitempty"`
	Progress        int                        `json:"progress,omitempty"`
	Extra           map[string]json.RawMessage `json:"-"`
}

// NewActionContext 创建一个分区完备的空 ActionContext。
func NewActionContext() *ActionContext {
	return &ActionContext{
		WorkflowContext: make(map[string]any),
		NodeOutputs:     make(map[string]map[string]any),
		RuntimeState:    make(map[string]any),
		Artifacts:       make(map[string]any),
	}
}

// EnsurePartitions 确保上下文中的四个分区字典均已初始化。
func (c *ActionContext) EnsurePartitions() {
	if c.WorkflowContext == nil {
		c.WorkflowContext = make(map[string]any)
	}
	if c.NodeOutputs == nil {
		c.NodeOutputs = make(map[string]map[string]any)
	}
	if c.RuntimeState == nil {
		c.RuntimeState = make(map[string]any)
	}
	if c.Artifacts == nil {
		c.Artifacts = make(map[string]any)
	}
}

// UnmarshalJSON 反序列化 ActionContext 并保留未知字段（兼容 Python 存量 MediaInfo.genres 对象数组、TorrentInfo.size 浮点及各类异形字段）。
func (c *ActionContext) UnmarshalJSON(data []byte) error {
	if isJSONNullOrEmpty(data) || !isJSONObject(data) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ActionContext
	out.Content = decodeFlexString(raw["content"])
	out.Torrents = decodeCompatTorrentContextList(raw["torrents"])
	out.Medias = decodeCompatMediaInfoList(raw["medias"])
	out.FileItems = decodeCompatFileItems(raw["fileitems"])
	out.Downloads = decodeCompatDownloadTasks(raw["downloads"])
	out.Sites = decodeCompatSiteItems(raw["sites"])
	out.Subscribes = decodeCompatSubscribeItems(raw["subscribes"])
	out.WorkflowContext = decodeFlexMap(raw["workflow_context"])
	out.NodeOutputs = decodeFlexNodeOutputs(raw["node_outputs"])
	out.RuntimeState = decodeFlexMap(raw["runtime_state"])
	out.Artifacts = decodeFlexMap(raw["artifacts"])
	out.ExecuteHistory = decodeCompatExecuteHistory(raw["execute_history"])
	out.Progress, _ = decodeFlexInt(raw["progress"])
	out.Extra = extractUnknownFields(raw, map[string]struct{}{
		"content": {}, "torrents": {}, "medias": {}, "fileitems": {}, "downloads": {},
		"sites": {}, "subscribes": {}, "workflow_context": {}, "node_outputs": {},
		"runtime_state": {}, "artifacts": {}, "execute_history": {}, "progress": {},
	})
	*c = out
	return nil
}

// MarshalJSON 序列化 ActionContext 并回写未知字段。
func (c ActionContext) MarshalJSON() ([]byte, error) {
	type alias ActionContext
	return marshalWithExtra(alias(c), c.Extra)
}

// ActionResult 表示单个动作执行后的结构化返回值。
type ActionResult struct {
	Success    bool           `json:"success"`
	Done       bool           `json:"done"`
	Message    string         `json:"message,omitempty"`
	Context    *ActionContext `json:"context,omitempty"`
	Outputs    map[string]any `json:"outputs,omitempty"`
	NextPolicy string         `json:"next_policy,omitempty"`
	Attempts   int            `json:"attempts,omitempty"`
}

// ContractField 描述动作契约中的单个输入/输出字段。
type ContractField struct {
	Name     string `json:"name"`
	Label    string `json:"label,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Merge    string `json:"merge,omitempty"`
	Identity string `json:"identity,omitempty"`
}

// ActionContract 描述动作的标准输入输出契约与默认并发键。
type ActionContract struct {
	Inputs          []ContractField `json:"inputs"`
	Outputs         []ContractField `json:"outputs"`
	ConditionFields []ContractField `json:"condition_fields"`
	ConcurrencyKey  string          `json:"concurrency_key,omitempty"`
}

// ActionMeta 描述对外暴露（如画布节点列表）的内置动作元信息。
type ActionMeta struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Contract    ActionContract `json:"contract"`
	Data        map[string]any `json:"data"`
}

// NormalizeJoinPolicy 将简写（all/any）与存量策略名统一规范化为内部标准值。
func NormalizeJoinPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "all_success":
		return "all_success"
	case "any", "any_success":
		return "any_success"
	case "all_done":
		return "all_done"
	case "fail_fast":
		return "fail_fast"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// NormalizeFailPolicy 规范化失败处理策略（默认 stop，兼容前端 abort 写法）。
func NormalizeFailPolicy(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" || v == "abort" {
		return "stop"
	}
	return v
}

// NormalizeBranchPolicy 规范化出边分支策略（默认 parallel）。
func NormalizeBranchPolicy(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "parallel"
	}
	return v
}

// WorkflowSimulateRequest 对应 POST /api/v1/workflow/simulate 请求体。
type WorkflowSimulateRequest struct {
	WorkflowID      int64            `json:"workflow_id,omitempty"`
	Actions         []Action         `json:"actions"`
	Flows           []ActionFlow     `json:"flows"`
	ExecutionConfig *ExecutionConfig `json:"execution_config,omitempty"`
	ExecutionState  *ExecutionState  `json:"execution_state,omitempty"`
	Scenario        string           `json:"scenario,omitempty"` // normal | empty_source | empty_filter | live_dry_run
}

// WorkflowSimulateDiagnostic 表示静态或动态推演诊断条目。
type WorkflowSimulateDiagnostic struct {
	Level   string  `json:"level"` // error | warning | info
	NodeID  *string `json:"node_id"`
	Message string  `json:"message"`
}

// PreviewItem 表示推演产出的可读预览条目。
type PreviewItem struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
}

// SimulatedNodeState 表示单个节点的模拟推演状态。
type SimulatedNodeState struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Type              string         `json:"type"`
	State             string         `json:"state"` // success | failed | skipped | unreached
	Message           string         `json:"message"`
	OutputsSummary    map[string]int `json:"outputs_summary"`
	Step              *int           `json:"step"`
	PreviewItems      []PreviewItem  `json:"preview_items"`
	DryRunIntercepted bool           `json:"dry_run_intercepted"`
}

// SimulatedEdgeState 表示单条连线的模拟推演状态。
type SimulatedEdgeState struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Target    string `json:"target"`
	Condition string `json:"condition,omitempty"`
	State     string `json:"state"` // matched | unmatched | skipped | failed
}

// WorkflowSimulateResponse 对应 POST /api/v1/workflow/simulate 响应体。
type WorkflowSimulateResponse struct {
	Success        bool                          `json:"success"`
	Scenario       string                        `json:"scenario"`
	Summary        string                        `json:"summary"`
	ExecutionOrder []string                      `json:"execution_order"`
	Nodes          map[string]SimulatedNodeState `json:"nodes"`
	Edges          map[string]SimulatedEdgeState `json:"edges"`
	Diagnostics    []WorkflowSimulateDiagnostic  `json:"diagnostics"`
}

// 内部 JSON 辅助函数：提取未知字段、合并扩展字段序列化、深拷贝。
func extractUnknownFields(raw map[string]json.RawMessage, known map[string]struct{}) map[string]json.RawMessage {
	var extra map[string]json.RawMessage
	for k, v := range raw {
		if _, ok := known[k]; !ok {
			if extra == nil {
				extra = make(map[string]json.RawMessage)
			}
			extra[k] = append(json.RawMessage(nil), v...)
		}
	}
	return extra
}

func marshalWithExtra(base any, extra map[string]json.RawMessage) ([]byte, error) {
	b, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return b, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range extra {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

func cloneViaJSON[T any](src *T) *T {
	if src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		cp := *src
		return &cp
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		cp := *src
		return &cp
	}
	return &out
}

func cloneSlice[T any](src []T) []T {
	if src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		out := make([]T, len(src))
		copy(out, src)
		return out
	}
	var out []T
	if err := json.Unmarshal(b, &out); err != nil {
		out = make([]T, len(src))
		copy(out, src)
	}
	return out
}

func deepCloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		out = make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
	}
	return out
}
