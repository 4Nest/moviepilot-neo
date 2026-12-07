"""
MCP 协议与工具调用的数据结构
"""

from typing import Any, Dict, List, Optional, Union

from pydantic import BaseModel, Field


class ToolCallRequest(BaseModel):
    """
    工具调用请求模型
    """
    tool_name: str = Field(..., description="工具名称（支持点号或下划线别名）")
    arguments: Dict[str, Any] = Field(default_factory=dict, description="工具参数")


class ToolCallData(BaseModel):
    """
    工具调用成功后的业务数据
    """
    result: str = Field(description="工具执行结果")


class McpToolAnnotations(BaseModel):
    """
    MCP 工具行为提示注解（用于客户端区分只读查询与写/高危删除操作）
    """
    title: Optional[str] = Field(default=None, description="工具展示标题")
    readOnlyHint: bool = Field(default=False, description="是否为只读工具")
    destructiveHint: bool = Field(default=False, description="是否可能执行删除或不可逆破坏操作")
    idempotentHint: bool = Field(default=False, description="重复调用是否幂等")
    openWorldHint: bool = Field(default=False, description="是否与外部站点/网络交互")


class McpToolInfo(BaseModel):
    """
    MCP 工具摘要
    """
    name: str = Field(description="工具名称")
    description: str = Field(default="", description="工具说明")
    inputSchema: Dict[str, Any] = Field(description="工具参数 JSON Schema")
    annotations: Optional[McpToolAnnotations] = Field(default=None, description="工具行为注解")


class McpResourceInfo(BaseModel):
    """
    MCP 只读资源摘要
    """
    uri: str = Field(description="资源 URI")
    name: str = Field(description="资源名称")
    description: str = Field(default="", description="资源说明")
    mimeType: str = Field(default="application/json", description="资源 MIME 类型")


class McpPromptArgument(BaseModel):
    """
    MCP 提示词参数定义
    """
    name: str = Field(description="参数名称")
    description: str = Field(default="", description="参数说明")
    required: bool = Field(default=False, description="是否必填")


class McpPromptInfo(BaseModel):
    """
    MCP 提示词模板摘要
    """
    name: str = Field(description="提示词名称")
    description: str = Field(default="", description="提示词说明")
    arguments: List[McpPromptArgument] = Field(default_factory=list, description="参数列表")


class McpJsonRpcErrorBody(BaseModel):
    """
    JSON-RPC 错误对象
    """
    code: int = Field(description="错误码")
    message: str = Field(description="错误信息")
    data: Optional[Any] = Field(default=None, description="附加错误数据")


class McpJsonRpcError(BaseModel):
    """
    JSON-RPC 错误响应
    """
    jsonrpc: str = Field(default="2.0", description="协议版本")
    id: Optional[Union[str, int]] = Field(default=None, description="请求ID")
    error: McpJsonRpcErrorBody = Field(description="错误对象")


class McpJsonRpcResponse(BaseModel):
    """
    JSON-RPC 成功响应
    """
    jsonrpc: str = Field(default="2.0", description="协议版本")
    id: Optional[Union[str, int]] = Field(default=None, description="请求ID")
    result: Any = Field(default=None, description="调用结果")


class McpApiKeyCreateRequest(BaseModel):
    """
    创建用户个人 MCP API 密钥的请求参数
    """
    name: str = Field(..., min_length=1, max_length=64, description="密钥备注名称")
    expires_days: Optional[int] = Field(
        default=None,
        ge=1,
        le=3650,
        description="有效期天数（留空表示永不过期，范围 1-3650 天）",
    )


class McpApiKeyInfo(BaseModel):
    """
    个人 MCP API 密钥脱敏元数据
    """
    key_id: str = Field(description="密钥唯一标识")
    name: str = Field(description="备注名称")
    key_prefix: str = Field(description="脱敏展示前缀")
    created_at: Optional[str] = Field(default=None, description="创建时间（UTC ISO8601）")
    expires_at: Optional[str] = Field(default=None, description="过期时间（UTC ISO8601）")
    last_used_at: Optional[str] = Field(default=None, description="最近使用时间（UTC ISO8601）")
    is_expired: bool = Field(default=False, description="是否已过期")


class McpApiKeyCreateResponse(McpApiKeyInfo):
    """
    创建个人 MCP API 密钥时的一次性返回结构（含仅返回一次的完整明文密钥）
    """
    api_key: str = Field(description="一次性完整明文密钥，关闭后不可再次查看")
