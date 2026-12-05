"""多板块范围日志系统的 Pydantic 数据模型与板块元数据定义。"""

from dataclasses import dataclass
from typing import Dict, List, Optional, Tuple

from pydantic import BaseModel, Field

from app.schemas.types import LogScope


@dataclass(frozen=True)
class LogScopeSpec:
    """单个日志板块的静态规格定义。"""

    id: LogScope
    name: str
    description: str
    category: str
    rel_path: str
    max_file_size_mb: int
    backup_count: int
    buffer_size: int


# 11 个 MECE 日志板块的有序元数据规格表（全系统单一真相源）
LOG_SCOPE_SPECS: Tuple[LogScopeSpec, ...] = (
    LogScopeSpec(
        id=LogScope.ALL,
        name="全部汇总",
        description="非插件全板块 INFO 及以上日志汇总",
        category="overview",
        rel_path="moviepilot.log",
        max_file_size_mb=5,
        backup_count=10,
        buffer_size=5000,
    ),
    LogScopeSpec(
        id=LogScope.SUBSCRIBE,
        name="订阅与追更",
        description="订阅刷新、搜索补全、匹配下载与进度追踪日志",
        category="business",
        rel_path="scopes/subscribe.log",
        max_file_size_mb=5,
        backup_count=10,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.SEARCH,
        name="搜索与站点",
        description="站点索引、RSS、Cookie 与资源检索日志",
        category="business",
        rel_path="scopes/search.log",
        max_file_size_mb=5,
        backup_count=6,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.DOWNLOAD,
        name="下载与任务",
        description="下载器调度、下载任务与目录管理日志",
        category="business",
        rel_path="scopes/download.log",
        max_file_size_mb=5,
        backup_count=6,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.TRANSFER,
        name="整理与刮削",
        description="文件整理、刮削、字幕、存储与目录监控日志",
        category="business",
        rel_path="scopes/transfer.log",
        max_file_size_mb=5,
        backup_count=8,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.METADATA,
        name="识别与元数据",
        description="标题识别与 TMDB、TVDB、豆瓣、Bangumi、AniList 元数据日志",
        category="business",
        rel_path="scopes/metadata.log",
        max_file_size_mb=5,
        backup_count=4,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.MEDIASERVER,
        name="媒体服务器",
        description="Emby、Jellyfin、Plex、飞牛、极空间等媒体库同步与 Webhook 日志",
        category="business",
        rel_path="scopes/mediaserver.log",
        max_file_size_mb=5,
        backup_count=4,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.WORKFLOW,
        name="工作流与计划任务",
        description="工作流编排执行与定时任务调度日志",
        category="business",
        rel_path="scopes/workflow.log",
        max_file_size_mb=5,
        backup_count=6,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.NOTIFICATION,
        name="通知与消息",
        description="Telegram、微信、AppPush 通知与命令、Agent 交互日志",
        category="business",
        rel_path="scopes/notification.log",
        max_file_size_mb=2,
        backup_count=5,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.PLUGIN,
        name="插件运行",
        description="插件加载、市场同步与插件运行汇总日志",
        category="plugin",
        rel_path="scopes/plugin.log",
        max_file_size_mb=5,
        backup_count=5,
        buffer_size=2000,
    ),
    LogScopeSpec(
        id=LogScope.SYSTEM,
        name="系统与异常",
        description="系统启动、认证、诊断、兜底及全系统非插件错误镜像日志",
        category="system",
        rel_path="scopes/system.log",
        max_file_size_mb=5,
        backup_count=10,
        buffer_size=2000,
    ),
)

LOG_SCOPE_SPEC_MAP: Dict[str, LogScopeSpec] = {
    spec.id.value: spec for spec in LOG_SCOPE_SPECS
}

# 单插件日志默认轮转配额与内存 RingBuffer 上限
PLUGIN_LOG_MAX_FILE_SIZE_MB = 5
PLUGIN_LOG_BACKUP_COUNT = 5
PLUGIN_LOG_BUFFER_SIZE = 1000


class LogRecordItem(BaseModel):
    """结构化日志记录条目，供查询接口与 SSE 实时推流共用。"""

    seq: int = Field(..., description="进程内全局单调递增序列号，磁盘历史回读记录为 0")
    timestamp: str = Field(..., description="格式化时间戳（YYYY-MM-DD HH:MM:SS,mmm）")
    epoch_ms: int = Field(..., description="日志产生时间的毫秒级 Unix 时间戳")
    level: str = Field(..., description="日志级别（DEBUG/INFO/WARNING/ERROR/CRITICAL）")
    scope: str = Field(..., description="归属日志板块标识")
    source: str = Field(..., description="调用来源文件名或模块名")
    message: str = Field(..., description="脱敏后的日志消息正文")
    trace_id: Optional[str] = Field(default=None, description="链路追踪短 ID")
    subscribe_id: Optional[int] = Field(default=None, description="关联订阅 ID")
    workflow_id: Optional[int] = Field(default=None, description="关联工作流 ID")
    job_id: Optional[str] = Field(default=None, description="关联定时任务 ID")
    plugin_id: Optional[str] = Field(default=None, description="关联插件 ID")
    raw: str = Field(..., description="与落盘一致的原始日志文本")


class LogScopeInfo(BaseModel):
    """单个系统日志板块的状态概览。"""

    id: str = Field(..., description="板块唯一标识")
    name: str = Field(..., description="板块中文名称")
    description: str = Field(..., description="板块职责说明")
    category: str = Field(..., description="板块分类（overview/business/system/plugin）")
    file_size: int = Field(default=0, description="板块全部日志文件磁盘总占用（字节）")
    latest_seq: int = Field(default=0, description="该板块当前最新内存日志序列号")
    error_count_1h: int = Field(default=0, description="近 1 小时 ERROR 及 CRITICAL 计数")
    warn_count_1h: int = Field(default=0, description="近 1 小时 WARNING 计数")


class LogPluginScopeInfo(BaseModel):
    """单个插件独立日志板块的状态概览。"""

    id: str = Field(..., description="插件板块标识（格式 plugin:<plugin_id>）")
    plugin_id: str = Field(..., description="插件唯一 ID")
    name: str = Field(..., description="插件展示名称")
    file_size: int = Field(default=0, description="该插件全部日志文件磁盘总占用（字节）")
    latest_seq: int = Field(default=0, description="该插件当前最新内存日志序列号")
    error_count_1h: int = Field(default=0, description="近 1 小时 ERROR 及 CRITICAL 计数")
    warn_count_1h: int = Field(default=0, description="近 1 小时 WARNING 计数")


class LogScopesResponse(BaseModel):
    """日志板块列表与磁盘配额总览响应。"""

    scopes: List[LogScopeInfo] = Field(default_factory=list, description="11 个系统板块概览列表")
    plugins: List[LogPluginScopeInfo] = Field(default_factory=list, description="独立插件日志概览列表")
    total_size: int = Field(default=0, description="日志目录全部文件总占用（字节）")
    total_quota_mb: int = Field(default=200, description="日志目录总磁盘配额上限（MB）")


class LogQueryResponse(BaseModel):
    """结构化日志分页查询响应。"""

    scope: str = Field(..., description="查询目标板块标识")
    items: List[LogRecordItem] = Field(default_factory=list, description="按时间正序排列的日志记录列表")
    next_cursor: Optional[str] = Field(default=None, description="向上加载更早历史日志的分页游标")
    latest_seq: int = Field(default=0, description="该板块当前最新内存日志序列号")
    has_more: bool = Field(default=False, description="是否仍有更早的历史日志可加载")
