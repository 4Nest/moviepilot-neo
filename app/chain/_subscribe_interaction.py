"""聊天机器人 /subscribes 交互式管理子模块（分页展示、按钮回调与文本状态机）。"""

import contextlib
from datetime import datetime
import html as html_utils
import re
from typing import Any, Callable, List, Optional, Tuple, Union

from app import schemas
from app.core.config import settings
from app.core.event import eventmanager
from app.db.models.subscribe import Subscribe
from app.db.subscribe_oper import SubscribeOper
from app.helper.interaction import (
    SlashInteractionManager,
    build_navigation_buttons,
    format_markdown_table,
    page_items,
    supports_interaction_buttons,
    supports_markdown,
    update_or_post_message,
)
from app.helper.server import MoviePilotServerHelper
from app.log import logger
from app.schemas.subscribe import (
    _compute_version_completed_episode,
    _resolve_schema_start_episode,
    compute_subscribe_completed_episode,
)
from app.schemas.types import EventType, MediaType, MessageChannel

# 全局 /subscribes 斜杠命令会话管理器
subscribe_interaction_manager = SlashInteractionManager()

BUTTON_PAGE_SIZE = 6
TEXT_PAGE_SIZE = 10


def parse_callback(callback_data: str) -> Optional[Tuple[str, str]]:
    """解析 /subscribes 按钮回调载荷，返回 (request_id, action)。"""
    if not callback_data.startswith("subscribes:"):
        return None
    parts = callback_data.split(":", 2)
    if len(parts) < 3 or not parts[1] or not parts[2]:
        return None
    return parts[1], parts[2]


def format_subscribe_state(state: Optional[str]) -> str:
    """将订阅状态码转换为中文展示文本。"""
    mapping = {
        "N": "新建",
        "R": "订阅中",
        "P": "待定",
        "S": "暂停",
    }
    return mapping.get(state or "", state or "-")


def _format_subscribe_state_badge(state: Optional[str]) -> str:
    """将订阅状态码转换为简洁克制的表格展示文案。"""
    mapping = {
        "N": "新建",
        "R": "订阅中",
        "P": "待定",
        "S": "暂停",
    }
    return mapping.get(state or "", state or "-")


def _get_valid_version_rules(subscribe: Subscribe) -> List[Any]:
    """提取订阅上配置的有效版本规则列表。"""
    rules = getattr(subscribe, "version_rules", None) or []
    return [rule for rule in rules if isinstance(rule, dict) or hasattr(rule, "id")]


def _resolve_subscribe_progress_counts(
    subscribe: Subscribe,
) -> Tuple[int, int, Optional[int]]:
    """
    计算与 Web 订阅卡片同源的进度计数，返回 ``(downloaded, total, washed)``。

    - 存在 ``version_rules``（单版本或多版本）时复用 ``compute_subscribe_completed_episode``，
      读取 ``version_progress`` 真实进度，避免展示父行冻结的旧 ``lack_episode``；
    - 无版本规则时按 ``total_episode - lack_episode`` 收敛至 ``[0, total_episode]``，
      开启洗版时额外返回已洗版达标集数 ``washed``。
    """
    raw_total = getattr(subscribe, "total_episode", None) or 0
    try:
        total = int(raw_total)
    except (TypeError, ValueError):
        return 0, 0, None
    if total <= 0:
        return 0, 0, None

    if _get_valid_version_rules(subscribe):
        completed = compute_subscribe_completed_episode(subscribe)
        if completed is None:
            return 0, total, None
        return min(max(int(completed), 0), total), total, None

    raw_lack = getattr(subscribe, "lack_episode", None)
    if raw_lack is None:
        start = _resolve_schema_start_episode(
            getattr(subscribe, "start_episode", None), fallback=1
        )
        lack = max(total - start + 1, 0) if total >= start else total
    else:
        try:
            lack = int(raw_lack)
        except (TypeError, ValueError):
            lack = total
    downloaded = min(max(total - lack, 0), total)

    effective_best = bool(getattr(subscribe, "best_version", None)) or bool(
        getattr(subscribe, "best_version_full", None)
    )
    washed: Optional[int] = None
    if effective_best:
        completed = compute_subscribe_completed_episode(subscribe)
        if completed is not None:
            washed = min(max(int(completed), 0), total)
    return downloaded, total, washed


def _resolve_subscribe_version_breakdown(subscribe: Subscribe) -> List[Tuple[str, int, int]]:
    """提取多版本订阅各启用版本的名称与独立进度 ``(name, done, total)``（仅 >1 个启用版本时返回）。"""
    rules = _get_valid_version_rules(subscribe)
    if len(rules) <= 1:
        return []
    parent_total = getattr(subscribe, "total_episode", None) or 0
    if parent_total <= 0 or getattr(subscribe, "type", None) != MediaType.TV.value:
        return []
    parent_start = _resolve_schema_start_episode(
        getattr(subscribe, "start_episode", None), fallback=1
    )
    progress_map = getattr(subscribe, "version_progress", None) or {}
    enabled_rules = [
        rule
        for rule in rules
        if (rule.get("enabled", True) if isinstance(rule, dict) else getattr(rule, "enabled", True))
    ]
    if len(enabled_rules) <= 1:
        return []
    breakdown: List[Tuple[str, int, int]] = []
    for idx, rule in enumerate(enabled_rules, start=1):
        rule_id = rule.get("id") if isinstance(rule, dict) else getattr(rule, "id", None)
        rule_name = (
            rule.get("name") if isinstance(rule, dict) else getattr(rule, "name", None)
        ) or f"版本{idx}"
        entry = progress_map.get(str(rule_id))
        done, version_total = _compute_version_completed_episode(
            subscribe,
            rule,
            entry,
            parent_start=parent_start,
            parent_total=parent_total,
            single_version=False,
        )
        if version_total > 0:
            breakdown.append((str(rule_name), done, version_total))
    return breakdown


def _resolve_subscribe_last_update(subscribe: Subscribe) -> Optional[str]:
    """汇总父行与现存版本规则中的最新更新时间，对齐 Web API 展示口径。"""
    candidates: List[Optional[str]] = [getattr(subscribe, "last_update", None)]
    rules = _get_valid_version_rules(subscribe)
    progress_map = getattr(subscribe, "version_progress", None) or {}
    if rules and isinstance(progress_map, dict):
        for rule in rules:
            rule_id = rule.get("id") if isinstance(rule, dict) else getattr(rule, "id", None)
            entry = progress_map.get(str(rule_id))
            if isinstance(entry, dict):
                candidates.append(entry.get("last_update"))
            elif entry is not None:
                candidates.append(getattr(entry, "last_update", None))
    latest_dt: Optional[datetime] = None
    latest_raw: Optional[str] = None
    fallback_raw: Optional[str] = None
    for value in candidates:
        if not value:
            continue
        text_val = str(value).strip()
        if not text_val:
            continue
        if fallback_raw is None:
            fallback_raw = text_val
        try:
            parsed = datetime.strptime(text_val, "%Y-%m-%d %H:%M:%S")
        except ValueError:
            continue
        if latest_dt is None or parsed > latest_dt:
            latest_dt = parsed
            latest_raw = text_val
    return latest_raw or fallback_raw


def _has_effective_best_version(subscribe: Subscribe) -> bool:
    """判断父订阅或任一启用版本规则是否开启了洗版。"""
    if getattr(subscribe, "best_version", None) or getattr(subscribe, "best_version_full", None):
        return True
    for rule in _get_valid_version_rules(subscribe):
        enabled = rule.get("enabled", True) if isinstance(rule, dict) else getattr(rule, "enabled", True)
        if not enabled:
            continue
        rule_settings = rule.get("settings") if isinstance(rule, dict) else getattr(rule, "settings", None)
        if isinstance(rule_settings, dict):
            if rule_settings.get("best_version") or rule_settings.get("best_version_full"):
                return True
        elif rule_settings is not None:
            if getattr(rule_settings, "best_version", None) or getattr(rule_settings, "best_version_full", None):
                return True
    return False


def _format_subscribe_progress_compact(subscribe: Subscribe) -> str:
    """构造适合 Telegram 原生表格单元格展示的紧凑季/进度文本。"""
    if subscribe.type == MediaType.MOVIE.value:
        return "电影"
    season = subscribe.season if subscribe.season is not None else 1
    downloaded, total, _ = _resolve_subscribe_progress_counts(subscribe)
    if total > 0:
        return f"S{season:02d} {downloaded}/{total}"
    return f"S{season:02d}"


def format_subscribe_list_html(
    subscribes: List[Subscribe],
    request_id: Optional[str] = None,
) -> str:
    """构造 Telegram 官方 Rich Message 原生表格（名称直接可点击进入单条详情）。"""
    rows = [
        '<tr><th align="center">ID</th><th align="left">名称</th>'
        '<th align="center">季/进度</th><th align="center">状态</th></tr>'
    ]
    for sub in subscribes:
        name = html_utils.escape(str(sub.name or "-"))
        year = html_utils.escape(str(sub.year)) if sub.year else ""
        if request_id:
            cb = html_utils.escape(f"subscribes:{request_id}:detail:{sub.id}")
            name_part = f'<tg-button type="callback_data" style="link" data="{cb}">{name}</tg-button>'
        else:
            name_part = f"<b>{name}</b>"
        title_cell = f"{name_part} ({year})" if year else name_part
        progress = html_utils.escape(_format_subscribe_progress_compact(sub))
        state = html_utils.escape(_format_subscribe_state_badge(sub.state))
        rows.append(
            f'<tr><td align="center"><code>{sub.id}</code></td>'
            f'<td align="left">{title_cell}</td>'
            f'<td align="center"><code>{progress}</code></td>'
            f'<td align="center">{state}</td></tr>'
        )
    return f'<table bordered striped compact>{"".join(rows)}</table>'


def _format_subscribe_detail_html(
    subscribe: Subscribe,
    *,
    notice: Optional[str] = None,
    confirm_delete: bool = False,
) -> str:
    """构造单条订阅详情卡的 Rich Message HTML 内容。"""
    blocks: List[str] = []
    if notice:
        blocks.append(f"<p><b>{html_utils.escape(notice)}</b></p>")
    if confirm_delete:
        blocks.append(
            "<p>⚠️ <b>确认删除该订阅？</b><br>"
            f"订阅：<b>{html_utils.escape(str(subscribe.name or '-'))}</b>（ID: <code>{subscribe.id}</code>）<br>"
            "删除后将停止自动追更，此操作不可恢复。</p>"
        )
    if blocks:
        blocks.append("<hr/>")

    progress_text = format_subscribe_progress(subscribe, include_washed=True)
    info_rows: List[Tuple[str, str]] = [
        ("编号", f"<code>{subscribe.id}</code>"),
        ("类型", html_utils.escape(str(subscribe.type or "-"))),
        ("进度", f"<code>{html_utils.escape(progress_text)}</code>"),
        ("状态", f"<b>{html_utils.escape(_format_subscribe_state_badge(subscribe.state))}</b>"),
    ]
    version_breakdown = _resolve_subscribe_version_breakdown(subscribe)
    if version_breakdown:
        version_text = " · ".join(
            f"{html_utils.escape(vname)} <code>{vdone}/{vtotal}</code>"
            for vname, vdone, vtotal in version_breakdown
        )
        info_rows.append(("版本", version_text))
    if _has_effective_best_version(subscribe):
        info_rows.append(("洗版", "<b>已开启</b>"))
    for label, attr in (
        ("质量", "quality"),
        ("分辨率", "resolution"),
        ("特效", "effect"),
        ("关键词", "keyword"),
    ):
        val = getattr(subscribe, attr, None)
        if val:
            info_rows.append((label, f"<code>{html_utils.escape(str(val))}</code>"))
    latest_update = _resolve_subscribe_last_update(subscribe)
    if latest_update:
        info_rows.append(("更新", f"<code>{html_utils.escape(latest_update)}</code>"))

    rows_html = "".join(
        f"<tr><td><b>{label}</b></td><td>{val_html}</td></tr>"
        for label, val_html in info_rows
    )
    blocks.append(f'<table striped compact>{rows_html}</table>')

    extra_lines: List[str] = []
    for label, attr in (
        ("包含规则", "include"),
        ("排除规则", "exclude"),
        ("简介", "description"),
    ):
        val = getattr(subscribe, attr, None)
        if val:
            text_val = str(val).strip()
            if len(text_val) > 240:
                text_val = text_val[:237].rstrip() + "…"
            extra_lines.append(f"<b>{label}</b>：{html_utils.escape(text_val)}")
    if extra_lines:
        blocks.append(
            f"<details><summary>规则与简介</summary><p>{'<br>'.join(extra_lines)}</p></details>"
        )
    return "\n".join(blocks)


def _get_subscribe_image(subscribe: Subscribe) -> Optional[str]:
    """提取可用于详情卡顶部展示的有效 HTTP 图片地址。"""
    for attr in ("backdrop", "poster"):
        val = getattr(subscribe, attr, None)
        if isinstance(val, str) and val.startswith(("http://", "https://")):
            return val
    return None


def format_subscribe_progress(
    subscribe: Subscribe,
    *,
    include_washed: bool = False,
) -> str:
    """构造订阅的季号和完成进度说明文本。"""
    if subscribe.type == MediaType.MOVIE.value:
        return "电影"
    season = subscribe.season if subscribe.season is not None else 1
    downloaded, total, washed = _resolve_subscribe_progress_counts(subscribe)
    if total > 0:
        if include_washed and washed is not None:
            return f"第{season}季 [{downloaded}/{total} · 洗版 {washed}/{total}]"
        return f"第{season}季 [{downloaded}/{total}]"
    return f"第{season}季"


def format_subscribe_list(
    subscribes: List[Subscribe],
    channel: Optional[MessageChannel],
) -> str:
    """根据消息渠道能力格式化订阅列表为 Markdown 表格或纯文本行。"""
    if supports_markdown(channel):
        rows = [
            [
                subscribe.id,
                subscribe.name,
                subscribe.type,
                subscribe.year or "-",
                format_subscribe_progress(subscribe),
                format_subscribe_state(subscribe.state),
            ]
            for subscribe in subscribes
        ]
        return format_markdown_table(
            headers=["ID", "名称", "类型", "年份", "季/进度", "状态"],
            rows=rows,
        )

    lines = []
    for subscribe in subscribes:
        lines.append(
            f"{subscribe.id}. {subscribe.name}（{subscribe.year or '-'}）"
            f" | {subscribe.type}"
            f" | {format_subscribe_progress(subscribe)}"
            f" | 状态：{format_subscribe_state(subscribe.state)}"
        )
    return "\n".join(lines)


def subscribe_prompt(awaiting_input: Optional[str]) -> str:
    """返回当前待输入模式的操作提示。"""
    if awaiting_input == "search":
        return "当前操作：搜索订阅，请输入订阅 ID，多个 ID 用空格分隔，或输入 all 搜索全部。"
    if awaiting_input == "delete":
        return "当前操作：删除订阅，请输入订阅 ID，多个 ID 用空格分隔。"
    return ""


def subscribe_usage_hint(awaiting_input: Optional[str]) -> str:
    """返回 /subscribes 交互的文本命令用法说明。"""
    if awaiting_input == "search":
        return "输入订阅 ID 或 all；输入 `取消` 返回列表，输入 `退出` 结束交互。"
    if awaiting_input == "delete":
        return "输入一个或多个订阅 ID；输入 `取消` 返回列表，输入 `退出` 结束交互。"
    return "可输入：`搜索 <id...|all>`、`删除 <id...>`、`刷新`、`刷新元数据`、`n`、`p`、`退出`。"


def parse_subscribe_ids(arg_str: str) -> List[int]:
    """从用户输入文本中提取全部数字订阅 ID。"""
    return [int(item) for item in re.findall(r"\d+", arg_str or "")]


# 延迟解析 UserOper / ServiceConfigHelper，避免极简测试桩环境在导入期触发 cache/security 初始化，同时允许测试直接 patch
UserOper: Any = None
ServiceConfigHelper: Any = None


def _get_user_oper_cls(user_oper_cls: Any = None) -> Any:
    """按需解析 UserOper 类型，优先使用显式注入或测试 patch 的类型。"""
    if user_oper_cls is not None:
        return user_oper_cls
    if UserOper is not None:
        return UserOper
    from app.db.user_oper import UserOper as RuntimeUserOper

    return RuntimeUserOper


def _get_notification_configs() -> List[Any]:
    """按需读取已启用的通知渠道配置；极简测试或配置未就绪时安全返回空列表。"""
    helper = ServiceConfigHelper
    if helper is None:
        try:
            from app.helper.service import ServiceConfigHelper as RuntimeServiceConfigHelper

            helper = RuntimeServiceConfigHelper
        except Exception:  # pylint: disable=broad-exception-caught
            return []
    try:
        return list(helper.get_notification_configs() or [])
    except Exception:  # pylint: disable=broad-exception-caught
        return []


def _is_telegram_rich_enabled(
    channel: Optional[MessageChannel],
    source: Optional[str] = None,
) -> bool:
    """判断当前渠道与来源是否开启了 Telegram Rich Message（按通知渠道配置精准判定）。"""
    if channel != MessageChannel.Telegram:
        return False
    try:
        from app.modules.telegram.rich import is_telegram_rich_enabled

        return is_telegram_rich_enabled(
            source=source,
            notification_configs=_get_notification_configs(),
        )
    except Exception:  # pylint: disable=broad-exception-caught
        return True


def _parse_csv_ids(raw_value: Any) -> List[str]:
    """解析逗号分隔的渠道 ID 白名单，去除空白与空项。"""
    if raw_value is None:
        return []
    return [item.strip() for item in str(raw_value).split(",") if item.strip()]


def _matches_channel_admin_config(
    channel_name: str,
    config: dict,
    uid_str: str,
) -> bool:
    """判断渠道配置中的管理员白名单（或单人 Telegram 私聊 CHAT_ID）是否命中指定 userid。"""
    admins = _parse_csv_ids(config.get(f"{channel_name.upper()}_ADMINS"))
    if admins:
        return uid_str in admins
    # 单人私聊 Telegram 机器人常见仅填 TELEGRAM_CHAT_ID 而留空 TELEGRAM_ADMINS；
    # 仅允许匹配正数私聊用户 ID，严格排除负数群组/频道 ID（如 -100xxx）。
    if channel_name == "telegram":
        chat_id = str(config.get("TELEGRAM_CHAT_ID") or "").strip()
        if chat_id and not chat_id.startswith("-") and uid_str == chat_id:
            return True
    return False


def _is_channel_configured_admin(
    channel_name: Optional[str],
    uid_str: str,
    source: Optional[str] = None,
) -> bool:
    """检查未在用户表绑定的机器人 userid 是否属于对应已启用通知渠道的管理员。"""
    if not channel_name or not uid_str:
        return False
    source_name = str(source).strip() if source else ""
    for conf in _get_notification_configs():
        if not getattr(conf, "enabled", True):
            continue
        conf_type = str(getattr(conf, "type", "") or "").strip().lower()
        if conf_type != channel_name:
            continue
        conf_name = str(getattr(conf, "name", "") or "").strip()
        if source_name and conf_name and conf_name != source_name:
            continue
        raw_config = getattr(conf, "config", None)
        if isinstance(raw_config, dict) and _matches_channel_admin_config(
            channel_name, raw_config, uid_str
        ):
            return True
    return False


def _resolve_bot_actor(
    channel: Optional[MessageChannel],
    userid: Optional[Union[str, int]],
    source: Optional[str] = None,
    *,
    user_oper_cls: Any = None,
) -> Tuple[bool, Optional[str]]:
    """
    将机器人消息中的渠道与 userid 解析为系统账号权限上下文 ``(is_admin, owner_username)``。

    权限解析顺序：
    1. 已在用户管理中绑定 ``*_userid`` 的系统账号优先：已禁用账号直接拒绝，规范超级管理员获得全局权限，
       其余绑定账号仅允许访问归属本人的订阅（不因渠道配置提权）；
    2. 未在用户管理绑定任何账号时，兼容已启用通知渠道的管理员配置（如 ``TELEGRAM_ADMINS``、
       单人私聊 ``TELEGRAM_CHAT_ID``、``WECHAT_ADMINS``），避免仅配置通知渠道的管理员看不到订阅；
    3. 均未命中时保持 fail-closed 返回 ``(False, None)``。
    """
    if userid is None or str(userid).strip() == "":
        return False, None
    uid_str = str(userid).strip()
    user_oper = _get_user_oper_cls(user_oper_cls)()
    user = None

    channel_name = None
    if channel is not None:
        channel_name = (
            channel.name.lower()
            if hasattr(channel, "name")
            else str(channel).strip().lower()
        )
    if channel_name:
        channel_key = f"{channel_name}_userid"
        mp_name = user_oper.get_name(**{channel_key: uid_str})
        if mp_name:
            user = user_oper.get_by_name(mp_name)
        if user is None:
            for candidate in user_oper.list() or []:
                candidate_settings = getattr(candidate, "settings", None)
                if not isinstance(candidate_settings, dict):
                    continue
                val = candidate_settings.get(channel_key)
                if val is not None and str(val).strip() == uid_str:
                    user = candidate
                    break

    if user is None and channel == MessageChannel.Web:
        user = user_oper.get_by_name(uid_str)

    if user is None:
        if _is_channel_configured_admin(channel_name, uid_str, source=source):
            return True, settings.SUPERUSER
        return False, None

    if not getattr(user, "is_active", True):
        return False, None

    user_name = getattr(user, "name", None)
    is_admin = bool(
        getattr(user, "is_superuser", False) and user_name == settings.SUPERUSER
    )
    return is_admin, user_name


def _can_bot_access_subscribe(
    subscribe: Optional[Subscribe],
    *,
    is_admin: bool,
    owner_username: Optional[str],
) -> bool:
    """判断机器人当前操作者是否有权查看、搜索或删除目标订阅。"""
    if not subscribe:
        return False
    if is_admin:
        return True
    return bool(owner_username) and getattr(subscribe, "username", None) == owner_username


def _list_visible_subscribes(
    subscribe_oper: Any,
    *,
    is_admin: bool,
    owner_username: Optional[str],
) -> List[Subscribe]:
    """按操作者权限范围列出可见订阅（管理员全量，普通用户仅本人，未绑定用户为空）。"""
    if is_admin:
        return list(subscribe_oper.list() or [])
    if not owner_username:
        return []
    list_by_user = getattr(subscribe_oper, "list_by_username", None)
    if callable(list_by_user):
        return list(list_by_user(owner_username) or [])
    return [
        sub
        for sub in (subscribe_oper.list() or [])
        if getattr(sub, "username", None) == owner_username
    ]


def _delete_single_subscribe(
    subscribe_oper: Any,
    subscribe: Subscribe,
    subscribe_id: int,
    *,
    event_mgr: Any = None,
    server_helper: Any = None,
    subscribe_lock_fn: Optional[Callable[[int], Any]] = None,
) -> None:
    """在订阅写锁保护下删除单条订阅、广播 SubscribeDeleted 事件并上报统计。"""
    active_event_mgr = event_mgr if event_mgr is not None else eventmanager
    active_server_helper = server_helper if server_helper is not None else MoviePilotServerHelper
    lock_cm = subscribe_lock_fn(subscribe_id) if callable(subscribe_lock_fn) else contextlib.nullcontext(True)
    with lock_cm as locked:
        if not locked:
            logger.warning(f"删除订阅 {subscribe_id} 获取写锁超时，跳过")
            return
        get_fn = getattr(subscribe_oper, "get", None)
        latest = get_fn(subscribe_id) if callable(get_fn) else subscribe
        if latest is None:
            return
        subscribe_info = latest.to_dict() if hasattr(latest, "to_dict") else (
            subscribe.to_dict() if hasattr(subscribe, "to_dict") else {}
        )
        subscribe_oper.delete(subscribe_id)
    active_event_mgr.send_event(
        EventType.SubscribeDeleted,
        {"subscribe_id": subscribe_id, "subscribe_info": subscribe_info},
    )
    active_server_helper.sub_done_async(
        {
            "tmdbid": subscribe.tmdbid,
            "doubanid": subscribe.doubanid,
            "bangumiid": subscribe.bangumiid,
            "anilistid": subscribe.anilistid,
            "media_source": subscribe.media_source,
            "media_id": subscribe.media_id,
            "season": subscribe.season,
        }
    )


def _toggle_single_subscribe_state(
    subscribe_oper: Any,
    subscribe: Subscribe,
    subscribe_id: int,
    *,
    subscribe_lock_fn: Optional[Callable[[int], Any]] = None,
) -> Tuple[bool, str]:
    """在写锁保护下切换单条订阅的暂停/运行状态（S <-> R）。"""
    lock_cm = (
        subscribe_lock_fn(subscribe_id)
        if callable(subscribe_lock_fn)
        else contextlib.nullcontext(True)
    )
    with lock_cm as locked:
        if not locked:
            return False, f"订阅【{subscribe.name}】正忙，请稍后重试"
        get_fn = getattr(subscribe_oper, "get", None)
        latest = get_fn(subscribe_id) if callable(get_fn) else subscribe
        if latest is None:
            return False, f"订阅 #{subscribe_id} 已不存在"
        next_state = "R" if getattr(latest, "state", None) == "S" else "S"
        update_fn = getattr(subscribe_oper, "update", None)
        if not callable(update_fn):
            return False, "当前环境不支持切换订阅状态"
        update_fn(subscribe_id, {"state": next_state})
    action_label = "▶️ 已恢复订阅" if next_state == "R" else "⏸️ 已暂停订阅"
    return True, f"{action_label}：{subscribe.name}"


def render_subscribe_detail(
    chain: Any,
    request: Any,
    subscribe: Subscribe,
    channel: MessageChannel,
    source: Optional[str],
    userid: Union[str, int],
    username: Optional[str],
    original_message_id: Optional[Union[str, int]] = None,
    original_chat_id: Optional[str] = None,
    *,
    notice: Optional[str] = None,
    confirm_delete: bool = False,
) -> None:
    """原地渲染单条订阅的富文本详情卡片与快捷操作按钮。"""
    is_telegram = channel == MessageChannel.Telegram
    is_telegram_rich = _is_telegram_rich_enabled(channel, source=source)
    title_suffix = f" ({subscribe.year})" if subscribe.year else ""
    title = f"{subscribe.name}{title_suffix}"
    if is_telegram_rich:
        text = _format_subscribe_detail_html(
            subscribe, notice=notice, confirm_delete=confirm_delete
        )
        parse_mode = "HTML"
    else:
        parts = [notice] if notice else []
        if confirm_delete:
            parts.append(f"确认删除订阅：{subscribe.name}（ID: {subscribe.id}）？")
        parts.append(
            f"ID：{subscribe.id} | 类型：{subscribe.type} | "
            f"{format_subscribe_progress(subscribe)} | 状态：{format_subscribe_state(subscribe.state)}"
        )
        text = "\n\n".join(parts)
        parse_mode = None

    buttons = None
    if supports_interaction_buttons(channel):
        if confirm_delete:
            buttons = [
                [
                    {
                        "text": "确认删除",
                        "callback_data": f"subscribes:{request.request_id}:item-cfmdel:{subscribe.id}",
                        "style": "danger",
                    },
                    {
                        "text": "取消",
                        "callback_data": f"subscribes:{request.request_id}:detail:{subscribe.id}",
                    },
                ]
            ]
        else:
            is_paused = getattr(subscribe, "state", None) == "S"
            buttons = [
                [
                    {
                        "text": "立即搜索",
                        "callback_data": f"subscribes:{request.request_id}:item-search:{subscribe.id}",
                        "style": "primary",
                    },
                    {
                        "text": "恢复订阅" if is_paused else "暂停订阅",
                        "callback_data": f"subscribes:{request.request_id}:item-toggle:{subscribe.id}",
                    },
                    {
                        "text": "删除订阅",
                        "callback_data": f"subscribes:{request.request_id}:item-askdel:{subscribe.id}",
                        "style": "danger",
                    },
                ],
                [
                    {
                        "text": f"复制 ID ({subscribe.id})",
                        "copy_text": {"text": str(subscribe.id)},
                        "callback_data": f"subscribes:{request.request_id}:detail:{subscribe.id}",
                    },
                    {
                        "text": "返回列表",
                        "callback_data": f"subscribes:{request.request_id}:back",
                    },
                    {
                        "text": "关闭",
                        "callback_data": f"subscribes:{request.request_id}:close",
                    },
                ],
            ]

    update_or_post_message(
        chain=chain,
        channel=channel,
        source=source,
        userid=userid,
        username=username,
        title=title,
        text=text,
        buttons=buttons,
        original_message_id=original_message_id,
        original_chat_id=original_chat_id,
        image=_get_subscribe_image(subscribe) if is_telegram else None,
        parse_mode=parse_mode,
    )


def render_subscribe_interaction(
    chain: Any,
    request: Any,
    channel: MessageChannel,
    source: Optional[str],
    userid: Union[str, int],
    username: Optional[str],
    original_message_id: Optional[Union[str, int]] = None,
    original_chat_id: Optional[str] = None,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    user_oper_cls: Any = UserOper,
    notice: Optional[str] = None,
) -> None:
    """渲染 /subscribes 当前分页视图与交互按钮（按操作者身份严格隔离可见范围）。"""
    is_admin, owner_username = _resolve_bot_actor(
        channel, userid, source=source, user_oper_cls=user_oper_cls
    )
    is_unbound = not is_admin and not owner_username
    subscribes = _list_visible_subscribes(
        subscribe_oper_cls(),
        is_admin=is_admin,
        owner_username=owner_username,
    )
    button_page_size = getattr(chain, "_button_page_size", BUTTON_PAGE_SIZE)
    text_page_size = getattr(chain, "_text_page_size", TEXT_PAGE_SIZE)
    page_size = button_page_size if supports_interaction_buttons(channel) else text_page_size
    page_subscribes, page, total_pages = page_items(subscribes, request.page, page_size)
    request.page = page

    is_telegram_rich = (
        channel == MessageChannel.Telegram
        and supports_interaction_buttons(channel)
        and _is_telegram_rich_enabled(channel, source=source)
    )
    parse_mode: Optional[str] = "HTML" if is_telegram_rich else None

    if is_unbound:
        if is_telegram_rich:
            text = (
                "<p>⚠️ <b>当前机器人账号未绑定系统用户，无法查看订阅。</b></p>\n"
                "<hr/>\n"
                "<p>请在 Web 端「用户管理」中绑定对应渠道的用户 ID，"
                "或在通知渠道设置中配置管理员名单后重试。</p>"
            )
        else:
            text = (
                "当前机器人账号未绑定系统用户，无法查看订阅。\n\n"
                "请在 Web 端「用户管理」中绑定对应渠道的用户 ID，或在通知渠道设置中配置管理员名单后重试。\n\n"
                "输入 `退出` 结束交互。"
            )
    elif subscribes:
        if is_telegram_rich:
            sections: List[str] = []
            if notice:
                sections.append(f"<p><b>{html_utils.escape(notice)}</b></p>")
            prompt_text = subscribe_prompt(request.awaiting_input)
            if prompt_text:
                sections.append(
                    f"<p>🧭 <b>{html_utils.escape(prompt_text)}</b><br>"
                    f"{html_utils.escape(subscribe_usage_hint(request.awaiting_input).replace('`', ''))}</p>"
                )
            if sections:
                sections.append("<hr/>")
            sections.append(
                format_subscribe_list_html(page_subscribes, request_id=request.request_id)
            )
            footer_suffix = " · 点击名称可管理" if request.request_id else ""
            sections.append(
                f"<footer>第 {page + 1} / {total_pages} 页 · 共 {len(subscribes)} 个订阅{footer_suffix}</footer>"
            )
            text = "\n".join(sections)
        else:
            body = format_subscribe_list(page_subscribes, channel=channel)
            footer = [
                notice or "",
                f"第 {page + 1}/{total_pages} 页，共 {len(subscribes)} 个订阅",
                subscribe_prompt(request.awaiting_input),
                subscribe_usage_hint(request.awaiting_input),
            ]
            text = "\n\n".join([body, *[line for line in footer if line]])
    else:
        if is_telegram_rich:
            sections = []
            if notice:
                sections.append(f"<p><b>{html_utils.escape(notice)}</b></p>")
                sections.append("<hr/>")
            sections.append("<p>当前没有任何订阅。</p>")
            text = "\n".join(sections)
        else:
            parts = [notice] if notice else []
            parts.append("当前没有任何订阅。\n\n输入 `退出` 结束交互。")
            text = "\n\n".join(parts)

    buttons = None
    if supports_interaction_buttons(channel):
        buttons = build_navigation_buttons(
            "subscribes",
            request,
            page,
            total_pages,
            refresh_action="refresh-list",
        )
        if not is_unbound:
            if is_admin:
                buttons.append(
                    [
                        {
                            "text": "全量搜索",
                            "callback_data": f"subscribes:{request.request_id}:search-all",
                            "style": "primary",
                        },
                        {
                            "text": "刷新订阅",
                            "callback_data": f"subscribes:{request.request_id}:refresh",
                        },
                        {
                            "text": "刷新元数据",
                            "callback_data": f"subscribes:{request.request_id}:metadata",
                        },
                    ]
                )
                buttons.append(
                    [
                        {
                            "text": "按 ID 搜索",
                            "callback_data": f"subscribes:{request.request_id}:search",
                        },
                        {
                            "text": "批量删除",
                            "callback_data": f"subscribes:{request.request_id}:delete",
                            "style": "danger",
                        },
                        {
                            "text": "关闭",
                            "callback_data": f"subscribes:{request.request_id}:close",
                        },
                    ]
                )
            else:
                buttons.append(
                    [
                        {
                            "text": "搜索全部",
                            "callback_data": f"subscribes:{request.request_id}:search-all",
                            "style": "primary",
                        },
                        {
                            "text": "按 ID 搜索",
                            "callback_data": f"subscribes:{request.request_id}:search",
                        },
                    ]
                )
                buttons.append(
                    [
                        {
                            "text": "批量删除",
                            "callback_data": f"subscribes:{request.request_id}:delete",
                            "style": "danger",
                        },
                        {
                            "text": "刷新列表",
                            "callback_data": f"subscribes:{request.request_id}:refresh-list",
                        },
                        {
                            "text": "关闭",
                            "callback_data": f"subscribes:{request.request_id}:close",
                        },
                    ]
                )
        else:
            buttons.append(
                [
                    {
                        "text": "刷新列表",
                        "callback_data": f"subscribes:{request.request_id}:refresh-list",
                    },
                    {
                        "text": "关闭",
                        "callback_data": f"subscribes:{request.request_id}:close",
                    },
                ]
            )

    update_or_post_message(
        chain=chain,
        channel=channel,
        source=source,
        userid=userid,
        username=username,
        title="订阅管理",
        text=text,
        buttons=buttons,
        original_message_id=original_message_id,
        original_chat_id=original_chat_id,
        parse_mode=parse_mode,
    )


def run_refresh_action(
    chain: Any,
    channel: MessageChannel,
    source: str,
    userid: Union[str, int],
    username: str,
) -> None:
    """触发订阅站点刷新并反馈开始与完成通知。"""
    chain.post_message(
        schemas.Notification(
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="开始刷新订阅...",
        )
    )
    chain.refresh()
    chain.post_message(
        schemas.Notification(
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="订阅刷新执行完成",
        )
    )


def run_metadata_refresh_action(
    chain: Any,
    channel: MessageChannel,
    source: str,
    userid: Union[str, int],
    username: str,
) -> None:
    """触发订阅元数据刷新并反馈开始与完成通知。"""
    chain.post_message(
        schemas.Notification(
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="开始刷新订阅元数据...",
        )
    )
    chain.check()
    chain.post_message(
        schemas.Notification(
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="订阅元数据刷新完成",
        )
    )


def run_search_action(
    chain: Any,
    arg_str: str,
    channel: MessageChannel,
    source: str,
    userid: Union[str, int],
    username: str,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    user_oper_cls: Any = UserOper,
    is_admin: Optional[bool] = None,
    owner_username: Optional[str] = None,
) -> Tuple[bool, str]:
    """按用户输入执行全量或指定 ID 的手动订阅搜索（严格隔离非管理员访问范围）。"""
    if is_admin is None and owner_username is None:
        is_admin, owner_username = _resolve_bot_actor(
            channel, userid, source=source, user_oper_cls=user_oper_cls
        )
    normalized = (arg_str or "").strip()
    if not normalized or normalized.lower() in {"all", "全部", "所有"}:
        if is_admin:
            chain.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="开始搜索所有订阅...",
                )
            )
            chain.search(state="N,R,P", manual=True)
            return True, "所有订阅搜索完成"
        visible_subscribes = [
            sub
            for sub in _list_visible_subscribes(
                subscribe_oper_cls(),
                is_admin=False,
                owner_username=owner_username,
            )
            if getattr(sub, "state", None) != "S"
        ]
        if not visible_subscribes:
            return False, "当前没有任何可搜索的订阅"
        searched_names = []
        for subscribe in visible_subscribes:
            chain.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=f"开始搜索订阅【{subscribe.name}】...",
                )
            )
            chain.search(sid=subscribe.id, manual=True)
            searched_names.append(subscribe.name)
        return True, f"已完成 {len(searched_names)} 个订阅搜索：{', '.join(searched_names)}"

    subscribe_ids = parse_subscribe_ids(normalized)
    if not subscribe_ids:
        return False, "请输入订阅 ID，多个 ID 用空格分隔，或输入 all"

    subscribeoper = subscribe_oper_cls()
    missing = []
    searched = []
    for subscribe_id in dict.fromkeys(subscribe_ids):
        subscribe = subscribeoper.get(subscribe_id)
        if not _can_bot_access_subscribe(
            subscribe,
            is_admin=bool(is_admin),
            owner_username=owner_username,
        ):
            missing.append(str(subscribe_id))
            continue
        if getattr(subscribe, "state", None) == "S":
            missing.append(str(subscribe_id))
            continue
        chain.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title=f"开始搜索订阅【{subscribe.name}】...",
            )
        )
        chain.search(sid=subscribe_id, manual=True)
        searched.append(subscribe.name)

    if not searched and missing:
        return False, f"未找到订阅：{', '.join(missing)}"

    message = f"已完成 {len(searched)} 个订阅搜索"
    if searched:
        message += f"：{', '.join(searched)}"
    if missing:
        message += f"；未找到：{', '.join(missing)}"
    return True, message


def delete_subscribes(
    arg_str: str,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    event_mgr: Any = eventmanager,
    server_helper: Any = MoviePilotServerHelper,
    is_admin: Optional[bool] = None,
    owner_username: Optional[str] = None,
    subscribe_lock_fn: Optional[Callable[[int], Any]] = None,
) -> Tuple[bool, str]:
    """按空格分隔的订阅 ID 批量删除订阅并广播删除事件；传入权限上下文时严格隔离归属。"""
    subscribe_ids = parse_subscribe_ids(arg_str)
    if not subscribe_ids:
        return False, "请输入至少一个有效的订阅 ID"

    enforce_acl = is_admin is not None or owner_username is not None
    subscribeoper = subscribe_oper_cls()
    deleted = []
    missing = []
    for subscribe_id in dict.fromkeys(subscribe_ids):
        subscribe = subscribeoper.get(subscribe_id)
        if not subscribe:
            missing.append(str(subscribe_id))
            continue
        if enforce_acl and not _can_bot_access_subscribe(
            subscribe,
            is_admin=bool(is_admin),
            owner_username=owner_username,
        ):
            missing.append(str(subscribe_id))
            continue
        deleted.append(subscribe.name)
        _delete_single_subscribe(
            subscribeoper,
            subscribe,
            subscribe_id,
            event_mgr=event_mgr,
            server_helper=server_helper,
            subscribe_lock_fn=subscribe_lock_fn,
        )

    if not deleted and missing:
        return False, f"未找到订阅：{', '.join(missing)}"

    message = f"已删除 {len(deleted)} 个订阅"
    if deleted:
        message += f"：{', '.join(deleted)}"
    if missing:
        message += f"；未找到：{', '.join(missing)}"
    return True, message


def remote_list(
    chain: Any,
    arg_str: str = "",
    channel: MessageChannel = None,
    userid: Union[str, int] = None,
    source: Optional[str] = None,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    user_oper_cls: Any = UserOper,
) -> None:
    """处理 /subscribes 命令入口，支持附带子命令或直接展示分页列表。"""
    request = subscribe_interaction_manager.create_or_replace(
        user_id=userid,
        command="/subscribes",
        channel=channel,
        source=source,
        username=None,
    )
    normalized_arg = (arg_str or "").strip()
    if normalized_arg and chain.handle_text_interaction(
        channel=channel,
        source=source,
        userid=userid,
        username="",
        text=normalized_arg,
    ):
        return
    render_subscribe_interaction(
        chain=chain,
        request=request,
        channel=channel,
        source=source,
        userid=userid,
        username="",
        subscribe_oper_cls=subscribe_oper_cls,
        user_oper_cls=user_oper_cls,
    )


def handle_callback_interaction(
    chain: Any,
    callback_data: str,
    channel: MessageChannel,
    source: str,
    userid: Union[str, int],
    username: str,
    original_message_id: Optional[Union[str, int]] = None,
    original_chat_id: Optional[str] = None,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    user_oper_cls: Any = UserOper,
) -> bool:
    """处理 /subscribes 交互按钮回调。"""
    parsed = chain.parse_callback(callback_data)
    if not parsed:
        return False

    request_id, action = parsed
    request = subscribe_interaction_manager.get_by_id(request_id, userid)
    if not request:
        chain.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="订阅交互已失效，请重新发送 /subscribes",
            )
        )
        return True

    request.channel = channel
    request.source = source
    request.username = username

    if action == "close":
        subscribe_interaction_manager.remove(request.request_id)
        update_or_post_message(
            chain=chain,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="订阅管理",
            text="订阅交互已结束",
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
        )
        return True

    is_admin, owner_username = _resolve_bot_actor(
        channel, userid, source=source, user_oper_cls=user_oper_cls
    )
    notice: Optional[str] = None
    action_name, _, action_arg = action.partition(":")

    if action_name in {"detail", "item-search", "item-toggle", "item-askdel", "item-cfmdel"}:
        request.awaiting_input = None
        if not action_arg.isdigit():
            notice = "无效的订阅编号，列表已刷新"
        else:
            subscribe_id = int(action_arg)
            subscribeoper = subscribe_oper_cls()
            subscribe = subscribeoper.get(subscribe_id)
            if not _can_bot_access_subscribe(
                subscribe, is_admin=is_admin, owner_username=owner_username
            ):
                notice = f"未找到订阅 #{subscribe_id} 或无操作权限"
            elif action_name == "detail":
                render_subscribe_detail(
                    chain=chain,
                    request=request,
                    subscribe=subscribe,
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    original_message_id=original_message_id,
                    original_chat_id=original_chat_id,
                )
                return True
            elif action_name == "item-askdel":
                render_subscribe_detail(
                    chain=chain,
                    request=request,
                    subscribe=subscribe,
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    original_message_id=original_message_id,
                    original_chat_id=original_chat_id,
                    confirm_delete=True,
                )
                return True
            elif action_name == "item-cfmdel":
                sub_name = subscribe.name
                _delete_single_subscribe(
                    subscribeoper,
                    subscribe,
                    subscribe_id,
                    subscribe_lock_fn=getattr(chain, "subscribe_lock", None),
                )
                notice = f"🗑️ 已删除订阅：{sub_name}"
            elif action_name == "item-toggle":
                _, toggle_msg = _toggle_single_subscribe_state(
                    subscribeoper,
                    subscribe,
                    subscribe_id,
                    subscribe_lock_fn=getattr(chain, "subscribe_lock", None),
                )
                latest = subscribeoper.get(subscribe_id) or subscribe
                render_subscribe_detail(
                    chain=chain,
                    request=request,
                    subscribe=latest,
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    original_message_id=original_message_id,
                    original_chat_id=original_chat_id,
                    notice=toggle_msg,
                )
                return True
            elif action_name == "item-search":
                if getattr(subscribe, "state", None) == "S":
                    search_notice = f"⏸️ 订阅【{subscribe.name}】当前已暂停，请先恢复后再搜索"
                else:
                    chain.search(sid=subscribe_id, manual=True)
                    search_notice = f"✅ 已完成订阅搜索：{subscribe.name}"
                latest = subscribeoper.get(subscribe_id) or subscribe
                render_subscribe_detail(
                    chain=chain,
                    request=request,
                    subscribe=latest,
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    original_message_id=original_message_id,
                    original_chat_id=original_chat_id,
                    notice=search_notice,
                )
                return True
    elif action == "page-prev":
        request.page = max(0, request.page - 1)
        request.awaiting_input = None
    elif action == "page-next":
        request.page += 1
        request.awaiting_input = None
    elif action in {"search", "delete"}:
        request.awaiting_input = action
    elif action == "search-all":
        request.awaiting_input = None
        _, search_msg = run_search_action(
            chain,
            "all",
            channel,
            source,
            userid,
            username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
            is_admin=is_admin,
            owner_username=owner_username,
        )
        notice = f"🔍 {search_msg}"
    elif action == "refresh":
        request.awaiting_input = None
        if is_admin:
            chain.refresh()
            notice = "✅ 订阅站点刷新已完成"
        else:
            notice = "⛔ 仅管理员可执行此操作"
    elif action in {"refresh-list", "back"}:
        request.awaiting_input = None
    elif action == "metadata":
        request.awaiting_input = None
        if is_admin:
            chain.check()
            notice = "✅ 订阅元数据刷新已完成"
        else:
            notice = "⛔ 仅管理员可执行此操作"

    render_subscribe_interaction(
        chain=chain,
        request=request,
        channel=channel,
        source=source,
        userid=userid,
        username=username,
        original_message_id=original_message_id,
        original_chat_id=original_chat_id,
        subscribe_oper_cls=subscribe_oper_cls,
        user_oper_cls=user_oper_cls,
        notice=notice,
    )
    return True


def _notify_and_render(
    chain: Any,
    request: Any,
    *,
    channel: MessageChannel,
    source: str,
    userid: Union[str, int],
    username: str,
    title: str,
    subscribe_oper_cls: Any,
    user_oper_cls: Any = UserOper,
) -> None:
    """发送操作结果反馈消息并重新渲染交互页。"""
    chain.post_message(
        schemas.Notification(
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title=title,
        )
    )
    render_subscribe_interaction(
        chain=chain,
        request=request,
        channel=channel,
        source=source,
        userid=userid,
        username=username,
        subscribe_oper_cls=subscribe_oper_cls,
        user_oper_cls=user_oper_cls,
    )


def handle_text_interaction(
    chain: Any,
    channel: MessageChannel,
    source: str,
    userid: Union[str, int],
    username: str,
    text: str,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    user_oper_cls: Any = UserOper,
    event_mgr: Any = eventmanager,
    server_helper: Any = MoviePilotServerHelper,
) -> bool:
    """处理 /subscribes 会话期间用户的文本补充输入。"""
    request = subscribe_interaction_manager.get_by_user(userid)
    if not request:
        return False

    request.channel = channel
    request.source = source
    request.username = username

    normalized = (text or "").strip()
    lowered = normalized.lower()

    if lowered in {"退出", "关闭", "q", "quit", "exit"}:
        subscribe_interaction_manager.remove(request.request_id)
        chain.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="订阅交互已结束",
                save_history=False,
            )
        )
        return True

    if lowered in {"取消", "cancel", "返回", "back", "刷新列表", "列表", "list"}:
        request.awaiting_input = None
        render_subscribe_interaction(
            chain=chain,
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    is_admin, owner_username = _resolve_bot_actor(
        channel, userid, source=source, user_oper_cls=user_oper_cls
    )

    if lowered in {"刷新", "refresh"}:
        request.awaiting_input = None
        if is_admin:
            run_refresh_action(chain, channel, source, userid, username)
        else:
            chain.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="仅管理员可执行此操作",
                )
            )
        render_subscribe_interaction(
            chain=chain,
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    if lowered in {"元数据", "刷新元数据", "metadata"}:
        request.awaiting_input = None
        if is_admin:
            run_metadata_refresh_action(chain, channel, source, userid, username)
        else:
            chain.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="仅管理员可执行此操作",
                )
            )
        render_subscribe_interaction(
            chain=chain,
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    if lowered in {"p", "prev", "上一页", "n", "next", "下一页"}:
        request.awaiting_input = None
        if lowered in {"p", "prev", "上一页"}:
            request.page = max(0, request.page - 1)
        else:
            request.page += 1
        render_subscribe_interaction(
            chain=chain,
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    search_match = re.match(r"^(?:搜索|search)\s+(.+)$", normalized, re.IGNORECASE)
    delete_match = re.match(r"^(?:删除|delete)\s+(.+)$", normalized, re.IGNORECASE)

    if request.awaiting_input == "search":
        search_arg = search_match.group(1) if search_match else normalized
        _, message = run_search_action(
            chain,
            search_arg,
            channel,
            source,
            userid,
            username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
            is_admin=is_admin,
            owner_username=owner_username,
        )
        request.awaiting_input = None
        _notify_and_render(
            chain, request, channel=channel, source=source, userid=userid,
            username=username, title=message, subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    if request.awaiting_input == "delete":
        delete_arg = delete_match.group(1) if delete_match else normalized
        _, message = delete_subscribes(
            delete_arg,
            subscribe_oper_cls=subscribe_oper_cls,
            event_mgr=event_mgr,
            server_helper=server_helper,
            is_admin=is_admin,
            owner_username=owner_username,
            subscribe_lock_fn=getattr(chain, "subscribe_lock", None),
        )
        request.awaiting_input = None
        _notify_and_render(
            chain, request, channel=channel, source=source, userid=userid,
            username=username, title=message, subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    if search_match:
        _, message = run_search_action(
            chain,
            search_match.group(1),
            channel,
            source,
            userid,
            username,
            subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
            is_admin=is_admin,
            owner_username=owner_username,
        )
        _notify_and_render(
            chain, request, channel=channel, source=source, userid=userid,
            username=username, title=message, subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    if delete_match:
        _, message = delete_subscribes(
            delete_match.group(1),
            subscribe_oper_cls=subscribe_oper_cls,
            event_mgr=event_mgr,
            server_helper=server_helper,
            is_admin=is_admin,
            owner_username=owner_username,
            subscribe_lock_fn=getattr(chain, "subscribe_lock", None),
        )
        _notify_and_render(
            chain, request, channel=channel, source=source, userid=userid,
            username=username, title=message, subscribe_oper_cls=subscribe_oper_cls,
            user_oper_cls=user_oper_cls,
        )
        return True

    chain.post_message(
        schemas.Notification(
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title=subscribe_usage_hint(request.awaiting_input),
        )
    )
    return True


def remote_delete(
    chain: Any,
    arg_str: str,
    channel: MessageChannel,
    userid: Union[str, int] = None,
    source: Optional[str] = None,
    *,
    subscribe_oper_cls: Any = SubscribeOper,
    user_oper_cls: Any = UserOper,
    event_mgr: Any = eventmanager,
    server_helper: Any = MoviePilotServerHelper,
) -> None:
    """处理 /subscribe_delete 命令：按操作者权限逐条校验并删除，遇单个缺失/无权 ID 不中断后续删除。"""
    if not arg_str:
        chain.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                title="请输入正确的命令格式：/subscribe_delete [id]，[id]为订阅编号",
                userid=userid,
                save_history=False,
            )
        )
        return
    is_admin, owner_username = _resolve_bot_actor(
        channel, userid, source=source, user_oper_cls=user_oper_cls
    )
    ok, message = delete_subscribes(
        str(arg_str),
        subscribe_oper_cls=subscribe_oper_cls,
        event_mgr=event_mgr,
        server_helper=server_helper,
        is_admin=is_admin,
        owner_username=owner_username,
        subscribe_lock_fn=getattr(chain, "subscribe_lock", None),
    )
    if not ok or "未找到" in message:
        chain.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                title=message,
                userid=userid,
                save_history=False,
            )
        )
    if ok:
        chain.remote_list(channel=channel, userid=userid, source=source)
