"""生成正式版 Telegram 公告（优先 Rich Message，附经典 HTML 降级）并校验发送结果；网络发送由发布工作流负责。"""

import argparse
import html
import json
import re
import sys
from pathlib import Path
from typing import Any, Optional
from urllib.parse import quote


RELEASE_CHANNEL = "@MoviePilot_NEO"
MAX_MESSAGE_LENGTH = 4096
RICH_MAX_HTML_LENGTH = 32768
RICH_SAFE_HTML_LENGTH = 30000
COLLAPSE_AFTER_ITEMS = 6
COLLAPSE_AFTER_LENGTH = 1200
DOCKER_HUB_IMAGE = "4nest/moviepilot-neo"
GHCR_IMAGE = "ghcr.io/4nest/moviepilot-neo"
SUPPORTED_PLATFORMS_LABEL = "amd64 · arm64"
SUPPORTED_PLATFORMS_FULL = "linux/amd64 & linux/arm64"
_INLINE_CODE_RE = re.compile(r"`([^`\n]+)`")


def _text_length(text: str) -> int:
    return len(text.encode("utf-16-le")) // 2


def _parse_release_lines(notes: str) -> list[str]:
    """校验并提取以 `- ` 开头的非空中文更新说明条目文本。"""
    lines = [line.strip() for line in notes.splitlines() if line.strip()]
    if not lines or any(not line.startswith("- ") for line in lines):
        raise ValueError("发布说明必须是非空的中文无序列表")
    return [line[2:].strip() for line in lines]


def _format_rich_inline(text: str) -> str:
    """安全转义 Rich HTML 文本，并将行内反引号片段转为 `<code>`（禁止原始 HTML 注入）。"""
    escaped = html.escape(text, quote=True)
    return _INLINE_CODE_RE.sub(lambda match: f"<code>{match.group(1)}</code>", escaped)


def _format_rich_note_item(item: str) -> str:
    """将单条更新说明格式化为 `<li>`，若含中文冒号主题前缀则加粗主题词提升扫读层次。"""
    sep_index = item.find("：")
    if 0 < sep_index <= 64:
        topic = item[:sep_index]
        detail = item[sep_index + 1:]
        return f"<li><b>{_format_rich_inline(topic)}</b>：{_format_rich_inline(detail)}</li>"
    return f"<li>{_format_rich_inline(item)}</li>"


def _render_rich_html(
    version: str,
    selected_items: list[str],
    total_count: int,
    collapsed: bool,
    repository_url: str,
    truncated: bool = False,
) -> str:
    """组装符合 Telegram Bot API 10.1+ 规范的正式版 Rich HTML 卡片。"""
    escaped_version = html.escape(version, quote=True)
    release_url = f"{repository_url}/releases/tag/{quote(version, safe='')}"
    docker_hub_url = f"https://hub.docker.com/r/{DOCKER_HUB_IMAGE}"
    docker_hub_pull = f"docker pull {DOCKER_HUB_IMAGE}:latest"
    ghcr_pull = f"docker pull {GHCR_IMAGE}:latest"

    list_items = [_format_rich_note_item(item) for item in selected_items]
    if truncated:
        list_items.append("<li>…更多改动请查看完整更新日志。</li>")
    notes_list_html = f"<ul>{''.join(list_items)}</ul>"

    if collapsed:
        notes_section = (
            f"<details><summary>✨ 更新内容（共 {total_count} 项）</summary>"
            f"{notes_list_html}</details>"
        )
    else:
        notes_section = f"<p><b>✨ 更新内容</b></p>\n{notes_list_html}"

    meta_table = (
        "<table bordered striped compact>"
        f"<tr><td>🏷 版本</td><td><b><code>{escaped_version}</code></b></td>"
        "<td>📦 渠道</td><td><b><code>latest</code></b></td></tr>"
        f"<tr><td>🖥 架构</td><td><code>{SUPPORTED_PLATFORMS_LABEL}</code></td>"
        "<td>🐳 仓库</td><td>Docker Hub · GHCR</td></tr>"
        "</table>"
    )

    pull_block = (
        "<p><b>🐳 镜像更新</b></p>\n"
        f"<pre>{html.escape(docker_hub_pull, quote=True)}\n"
        f"{html.escape(ghcr_pull, quote=True)}</pre>"
    )

    button_rows = (
        "<tg-button-row>"
        f'<tg-button type="copy_text" text="{html.escape(docker_hub_pull, quote=True)}">📋 复制 Docker Hub</tg-button>'
        f'<tg-button type="copy_text" text="{html.escape(ghcr_pull, quote=True)}">📋 复制 GHCR</tg-button>'
        "</tg-button-row>\n"
        "<tg-button-row>"
        f'<tg-button type="url" style="primary" url="{html.escape(release_url, quote=True)}">📄 完整更新日志</tg-button>'
        f'<tg-button type="url" url="{html.escape(docker_hub_url, quote=True)}">🐳 Docker Hub</tg-button>'
        f'<tg-button type="url" url="{html.escape(repository_url, quote=True)}">🏠 项目主页</tg-button>'
        "</tg-button-row>"
    )

    footer = (
        f"<footer>MoviePilot NEO · latest · {escaped_version} · "
        f"{html.escape(SUPPORTED_PLATFORMS_FULL, quote=True)}</footer>"
    )

    return (
        f"<p><b>🎬 MoviePilot NEO</b> <code>{escaped_version}</code> · <mark>正式版发布</mark></p>\n"
        f"{meta_table}\n"
        "<hr/>\n"
        f"{notes_section}\n"
        "<hr/>\n"
        f"{pull_block}\n"
        f"{button_rows}\n"
        f"{footer}"
    )


def build_rich_release_payload(version: str, notes: str, repository: str) -> dict[str, Any]:
    """生成 Telegram Bot API 10.1+ `sendRichMessage` 正式版公告载荷，超长自动按条裁剪不截断文本。"""
    items = _parse_release_lines(notes)
    repository_url = f"https://github.com/{quote(repository, safe='/')}"
    if _text_length(version) > 128:
        raise ValueError("版本号过长")

    plain_body_len = _text_length("\n\n".join(items))
    collapsed = len(items) > COLLAPSE_AFTER_ITEMS or plain_body_len > COLLAPSE_AFTER_LENGTH

    rich_html = _render_rich_html(
        version=version,
        selected_items=items,
        total_count=len(items),
        collapsed=collapsed,
        repository_url=repository_url,
        truncated=False,
    )
    if len(rich_html) > RICH_SAFE_HTML_LENGTH:
        selected: list[str] = []
        for item in items:
            candidate = _render_rich_html(
                version=version,
                selected_items=[*selected, item],
                total_count=len(items),
                collapsed=True,
                repository_url=repository_url,
                truncated=True,
            )
            if len(candidate) > RICH_SAFE_HTML_LENGTH:
                break
            selected.append(item)
        rich_html = _render_rich_html(
            version=version,
            selected_items=selected,
            total_count=len(items),
            collapsed=True,
            repository_url=repository_url,
            truncated=True,
        )
        if len(rich_html) > RICH_MAX_HTML_LENGTH:
            raise ValueError("版本号过长")

    return {
        "chat_id": RELEASE_CHANNEL,
        "rich_message": {
            "html": rich_html,
        },
    }


def build_release_payload(version: str, notes: str, repository: str) -> dict[str, Any]:
    """生成经典 `sendMessage`（HTML）公告载荷，用于向下兼容自动降级；安全保留改动文本与完整条目。"""
    items = _parse_release_lines(notes)
    entries = [f"• {item}" for item in items]
    # Docker 镜像标签保留原始版本格式（如 v2.16.23），与 build-custom.yml 实际推送标签及双架构一致。
    image_tag = version
    header = f"🎬 MoviePilot NEO {version}\n正式版发布"
    footer = (
        f"\n\n🐳 镜像更新\n"
        f"docker pull {DOCKER_HUB_IMAGE}:latest\n"
        f"docker pull {GHCR_IMAGE}:latest\n\n"
        f"🏷 标签 latest · {image_tag} · {SUPPORTED_PLATFORMS_LABEL}"
    )
    summary = "…更多改动请查看完整更新日志。"
    selected = entries
    # Telegram 限制的是解析格式后的文本，不能把 HTML 标签或转义字符重复计数。
    if _text_length(header + "\n\n" + "\n\n".join(entries) + footer) > MAX_MESSAGE_LENGTH:
        selected = []
        for entry in entries:
            candidate = header + "\n\n" + "\n\n".join([*selected, entry, summary]) + footer
            if _text_length(candidate) > MAX_MESSAGE_LENGTH:
                break
            selected.append(entry)
        selected.append(summary)
    body = "\n\n".join(selected)
    if _text_length(header + "\n\n" + body + footer) > MAX_MESSAGE_LENGTH:
        raise ValueError("版本号过长")
    formatted_body = html.escape(body)
    if len(selected) > COLLAPSE_AFTER_ITEMS or _text_length(body) > COLLAPSE_AFTER_LENGTH:
        formatted_body = f"<blockquote expandable>{formatted_body}</blockquote>"
    text = (
        f"🎬 <b>MoviePilot NEO</b> <code>{html.escape(version)}</code>\n"
        f"<b>正式版发布</b>\n\n"
        f"<b>✨ 更新内容</b>\n{formatted_body}\n\n"
        f"<b>🐳 镜像更新</b>\n"
        f"<code>docker pull {DOCKER_HUB_IMAGE}:latest</code>\n"
        f"<code>docker pull {GHCR_IMAGE}:latest</code>\n\n"
        f"<b>🏷 标签</b> <code>latest</code> · <code>{html.escape(image_tag)}</code> · {SUPPORTED_PLATFORMS_LABEL}"
    )
    repository_url = f"https://github.com/{quote(repository, safe='/')}"
    return {
        "chat_id": RELEASE_CHANNEL,
        "text": text,
        "parse_mode": "HTML",
        "link_preview_options": {"is_disabled": True},
        "reply_markup": {
            "inline_keyboard": [[
                {"text": "📄 完整更新日志", "url": f"{repository_url}/releases/tag/{quote(version, safe='')}"},
                {"text": "🐳 Docker Hub", "url": f"https://hub.docker.com/r/{DOCKER_HUB_IMAGE}"},
                {"text": "🏠 项目主页", "url": repository_url},
            ]],
        },
    }


def validate_telegram_response(response: Any) -> int:
    """确认 Telegram 已向目标频道发送消息，拒绝把 HTTP 成功误当作发送成功。"""
    if not isinstance(response, dict) or response.get("ok") is not True:
        raise ValueError("Telegram 发送失败，请检查机器人 Token、频道发文权限和 API 限制")
    result = response.get("result")
    if not isinstance(result, dict) or type(result.get("message_id")) is not int or result["message_id"] <= 0:
        raise ValueError("Telegram 未返回有效的消息编号")
    chat = result.get("chat")
    if not isinstance(chat, dict) or chat.get("type") != "channel" \
            or str(chat.get("username", "")).casefold() != RELEASE_CHANNEL[1:].casefold():
        raise ValueError("Telegram 返回的目标频道不匹配")
    return result["message_id"]


def should_fallback_to_legacy(response: Any) -> bool:
    """
    判断 `sendRichMessage` 的响应是否明确表示服务端拒绝发送且未发出消息，
    仅在此情况下允许无缝降级到经典 `sendMessage`；网络超时或非 JSON 响应绝不盲目降级以防重复发文。
    """
    if not isinstance(response, dict) or response.get("ok") is not False:
        return False
    error_code = response.get("error_code")
    # 401/403 属于 Token 无效或频道权限缺失，429 属于限流，降级同样无意义
    if error_code in {401, 403, 429}:
        return False
    return True


def main(argv: Optional[list[str]] = None) -> int:
    """生成发送载荷或验证 API 响应，执行过程不读取机器人凭证。"""
    parser = argparse.ArgumentParser(description="正式版 Telegram 发布公告")
    commands = parser.add_subparsers(dest="command", required=True)
    prepare = commands.add_parser("prepare")
    prepare.add_argument("--version", required=True)
    prepare.add_argument("--repository", required=True)
    prepare.add_argument("--notes-file", type=Path, required=True)
    prepare.add_argument("--output", type=Path, required=True)
    prepare.add_argument("--rich-output", type=Path, required=False, default=None)
    check = commands.add_parser("check")
    check.add_argument("--response-file", type=Path, required=True)
    check.add_argument("--mode", choices=("rich", "legacy"), default="legacy")
    fallback = commands.add_parser("should-fallback")
    fallback.add_argument("--response-file", type=Path, required=True)
    args = parser.parse_args(argv)
    try:
        if args.command == "prepare":
            notes_text = args.notes_file.read_text(encoding="utf-8")
            payload = build_release_payload(args.version, notes_text, args.repository)
            args.output.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
            if args.rich_output is not None:
                rich_payload = build_rich_release_payload(args.version, notes_text, args.repository)
                args.rich_output.write_text(json.dumps(rich_payload, ensure_ascii=False), encoding="utf-8")
        elif args.command == "should-fallback":
            response = json.loads(args.response_file.read_text(encoding="utf-8"))
            if should_fallback_to_legacy(response):
                desc = str(response.get("description") or "未知原因")
                code = response.get("error_code")
                print(f"sendRichMessage 被服务端拒绝（code={code}：{desc}），准备降级至经典 HTML 公告。", file=sys.stderr)
                return 0
            return 1
        else:
            response = json.loads(args.response_file.read_text(encoding="utf-8"))
            message_id = validate_telegram_response(response)
            suffix = "（Rich Message）" if args.mode == "rich" else ""
            print(f"正式版公告已发送{suffix}：https://t.me/{RELEASE_CHANNEL[1:]}/{message_id}")
    except (OSError, ValueError) as error:
        if args.command == "should-fallback":
            return 1
        print(f"Telegram 公告处理失败：{error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
