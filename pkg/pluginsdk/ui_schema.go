package pluginsdk

// UISchemaVersion 声明当前 JSON UI Schema 协议版本。
const UISchemaVersion = "1.0"

// UISectionKind 定义声明式插件界面支持的区块原语。
type UISectionKind string

const (
	SectionKindForm        UISectionKind = "form"
	SectionKindRuleTable   UISectionKind = "rule_table"
	SectionKindDryRunTable UISectionKind = "dry_run_table"
	SectionKindDataTable   UISectionKind = "data_table"
	SectionKindLogStream   UISectionKind = "log_stream"
	SectionKindActionBar   UISectionKind = "action_bar"
	SectionKindCardGrid    UISectionKind = "card_grid"
	SectionKindAlert       UISectionKind = "alert"
)

// UISchema 是插件返回的完整声明式前端描述（供 web/src/plugin-runtime 原生渲染）。
type UISchema struct {
	SchemaVersion string           `json:"schema_version"`
	PluginID      string           `json:"plugin_id"`
	Title         string           `json:"title"`
	Subtitle      string           `json:"subtitle,omitempty"`
	RenderMode    string           `json:"render_mode"` // json_schema | esm | hybrid
	ESMEntry      string           `json:"esm_entry,omitempty"`
	KPIs          []KPICard        `json:"kpis,omitempty"`
	HeaderActions []UIActionButton `json:"header_actions,omitempty"`
	Tabs          []UITab          `json:"tabs,omitempty"`
}

// KPICard 定义顶部等宽数字指标卡片。
type KPICard struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Value      string `json:"value"`
	Unit       string `json:"unit,omitempty"`
	Hint       string `json:"hint,omitempty"`
	Tone       string `json:"tone,omitempty"`        // neutral | info | success | warning | danger
	DataAction string `json:"data_action,omitempty"` // 可选动态拉取路径
	DataPath   string `json:"data_path,omitempty"`   // JSON 点路径提取值
}

// UITab 定义分栏标签页。
type UITab struct {
	ID       string      `json:"id"`
	Label    string      `json:"label"`
	Icon     string      `json:"icon,omitempty"`
	Badge    string      `json:"badge,omitempty"`
	Sections []UISection `json:"sections"`
}

// UISection 描述 Tab 内的一个功能区块。
type UISection struct {
	ID           string           `json:"id"`
	Title        string           `json:"title,omitempty"`
	Description  string           `json:"description,omitempty"`
	Kind         UISectionKind    `json:"kind"`
	Tone         string           `json:"tone,omitempty"` // alert 用：info | warning | danger | success
	DataAction   string           `json:"data_action,omitempty"`
	DataPath     string           `json:"data_path,omitempty"`
	SubmitAction string           `json:"submit_action,omitempty"`
	SubmitMethod string           `json:"submit_method,omitempty"` // 默认 POST
	Fields       []UIFormField    `json:"fields,omitempty"`
	Columns      []UITableColumn  `json:"columns,omitempty"`
	Rows         []map[string]any `json:"rows,omitempty"`
	Actions      []UIActionButton `json:"actions,omitempty"`
	LogScope     string           `json:"log_scope,omitempty"` // log_stream 用，如 plugin:SeedCleaner
	EmptyText    string           `json:"empty_text,omitempty"`
	Meta         map[string]any   `json:"meta,omitempty"`
}

// UIOption 描述下拉/多选选项。
type UIOption struct {
	Label       string `json:"label"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// UIVisibleRule 描述字段显隐联动条件。
type UIVisibleRule struct {
	Field  string `json:"field"`
	Equals any    `json:"equals,omitempty"`
}

// UIFormField 定义配置或动作表单字段。
type UIFormField struct {
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Type        string         `json:"type"` // text | textarea | number | boolean | select | multiselect | tags | password | cron | regex
	Placeholder string         `json:"placeholder,omitempty"`
	Help        string         `json:"help,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Default     any            `json:"default,omitempty"`
	Options     []UIOption     `json:"options,omitempty"`
	Min         *float64       `json:"min,omitempty"`
	Max         *float64       `json:"max,omitempty"`
	Step        *float64       `json:"step,omitempty"`
	ColSpan     int            `json:"col_span,omitempty"` // 1 或 2（两列网格）
	VisibleWhen *UIVisibleRule `json:"visible_when,omitempty"`
}

// UITableColumn 定义规则表 / Dry-Run 表 / 数据表的列模型。
type UITableColumn struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type,omitempty"` // text | number | bytes | badge | datetime | boolean | tags | actions
	Sortable bool   `json:"sortable,omitempty"`
	Width    string `json:"width,omitempty"`
	Mono     bool   `json:"mono,omitempty"` // tabular-nums 等宽数字
}

// UIActionButton 定义工具栏或行内可执行动作按钮。
type UIActionButton struct {
	ID              string         `json:"id"`
	Label           string         `json:"label"`
	Variant         string         `json:"variant,omitempty"` // primary | secondary | ghost | danger
	Icon            string         `json:"icon,omitempty"`
	Action          string         `json:"action"`           // 插件动作路径，如 /dry-run、/run
	Method          string         `json:"method,omitempty"` // 默认 POST
	ConfirmTitle    string         `json:"confirm_title,omitempty"`
	ConfirmMessage  string         `json:"confirm_message,omitempty"`
	Payload         map[string]any `json:"payload,omitempty"`
	RefreshAfter    bool           `json:"refresh_after,omitempty"`
	OpensDryRunView bool           `json:"opens_dry_run_view,omitempty"`
}
