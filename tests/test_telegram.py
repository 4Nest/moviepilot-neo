# -*- coding: utf-8 -*-
"""
Telegram 模块单元测试（pytest 原生）。
"""
import json
import warnings
from types import SimpleNamespace
from unittest.mock import MagicMock, Mock, patch

import pytest

from app.core.context import MediaInfo, Context, TorrentInfo
from app.core.metainfo import MetaInfo
from app.modules.telegram import TelegramModule
from app.modules.telegram.telegram import Telegram
from app.schemas import Notification
from app.schemas.types import MessageChannel
from app.schemas.types import MediaType


@pytest.fixture
def telegram():
    """构造 TeleBot 与 ImageHelper 均已打桩的 Telegram 实例。

    空 token 会让 Telegram.__init__ 提前返回、致 send_* 抛错，故用假 bot 让初始化完整、
    消息发送走内存桩；ImageHelper 打桩避免 send_medias/send_msg 按 poster_path 真实下载海报
    （否则对 raw.githubusercontent.com 等外链发起真实 HTTP，外部 IO 不可接受且拖慢用例）。
    with 上下文在 fixture 结束时自动停桩，即使实例化失败也不泄漏 patch。
    """
    with patch("app.modules.telegram.telegram.TeleBot") as mock_telebot_cls, \
            patch("app.modules.telegram.telegram.ImageHelper") as mock_image_cls:
        bot_instance = MagicMock()
        # get_me 用于初始化 bot 用户名，需返回带 username 的对象
        bot_instance.get_me.return_value = MagicMock(username="test_bot")
        # polling/stop 使用普通函数，避免后台线程执行 MagicMock 时在退出阶段产生锁竞争。
        bot_instance.infinity_polling = lambda *args, **kwargs: None
        bot_instance.stop_polling = lambda *args, **kwargs: None
        mock_telebot_cls.return_value = bot_instance
        mock_image_cls.return_value.fetch_image.return_value = b"fake-image-bytes"
        telegram = Telegram(TELEGRAM_TOKEN="fake_token", TELEGRAM_CHAT_ID="fake_chat_id")
        yield telegram
        telegram.stop()


def test_send_msg_success(telegram):
    """测试发送普通消息成功"""
    # 调用send_msg方法
    result = telegram.send_msg(
        title="📥 开始下载\n唐朝诡事录 (2022)S03E31-E32",
        text="\n🕒 时间： 2025-11-21 18:14:51\n🎭 类别： 国产剧\n🌐 站点： 天空\n🌟 质量： WEB-DL 2160p\n💾 大小： 1.68G\n⚡️ 促销： 未知\n🚨 H&R： 否\n📛 名称： \nStrange Tales of Tang Dynasty S03E31-E32 2025 2160p WEB-DL DDP5.1 H265-Pure@HDSWEB [唐朝诡事录之长安3 / 唐朝诡事录3 / 唐朝诡事录 第三部 / 唐朝诡事录·长安 / 唐诡3 / Horror Stories of Tang Dynasty Ⅲ / Strange Legend of Tang Dynasty Ⅲ 第3季 第31-32集 | 主演: 杨旭文 杨志刚 郜思雯 [内封简繁英多国软字幕] 【去头尾广告纯享版】[非伪去头] *发现未去净的广告或片头片尾，奖励魔力1W]"
    )

    # 验证返回值：send_msg 失败时返回 {"success": False}（非空字典，仅 truthy 检查会漏判），故显式断言 success
    assert result and result.get("success")


def test_telegram_parser_preserves_reply_to_message_id():
    """Telegram ForceReply 回复应保留来源消息和被回复消息的 message_id。"""
    module = TelegramModule()
    client_config = SimpleNamespace(name="telegram-test", config={})
    client = SimpleNamespace(bot_username="mp_bot")
    payload = {
        "update_id": 1,
        "message": {
            "message_id": 101,
            "from": {"id": 10001, "username": "tester"},
            "chat": {"id": 10001, "type": "private"},
            "text": "东张西望",
            "reply_to_message": {"message_id": 99, "text": "请输入节目关键词"},
        },
    }

    with patch.object(module, "get_config", return_value=client_config), patch.object(
        module, "get_instance", return_value=client
    ):
        message = module.message_parser(
            source="telegram-test",
            body=json.dumps(payload),
            form=None,
            args={},
        )

    assert message.text == "东张西望"
    assert message.message_id == 101
    assert message.chat_id == "10001"
    assert message.reply_to_message_id == 99

def test_send_msg_with_longtext(telegram):
    """测试发送长消息"""
    result = telegram.send_msg(
        title="MoviePilot助手",
        text="好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？好的，为您推荐一些近期热门的电视剧：\n\n*   *怪奇物语 (Stranger Things)* - 2016年，TMDB评分8.6\n*   *小丑回魂：欢迎来到德里镇* - 2025年，TMDB评分8.0\n*   *维京传奇* - 2013年，TMDB评分8.1\n*   *地狱客栈* - 2024年，TMDB评分8.7\n*   *超人回来了* - 2013年，TMDB评分7.7\n\n还有一些经典剧集也一直很受欢迎：\n\n*   *法律与秩序：特殊受害者* - 1999年，TMDB评分7.9\n*   *实习医生格蕾* - 2005年，TMDB评分8.2\n*   *邪恶力量* - 2005年，TMDB评分8.3\n*   *菜鸟老警* - 2018年，TMDB评分8.5\n*   *猎魔人* - 2019年，TMDB评分8.0\n*   *海军罪案调查处* - 2003年，TMDB评分7.6\n*   *塔尔萨之王* - 2022年，TMDB评分8.3\n*   *武士生死斗* - 2025年，TMDB评分8.1\n*   *嗜血法医* - 2006年，TMDB评分8.2\n*   *辛普森一家* - 1989年，TMDB评分8.0\n*   *无耻之徒* - 2011年，TMDB评分8.2\n*   *绝命毒师* - 2008年，TMDB评分8.9\n*   *法律与秩序* - 1990年，TMDB评分7.4\n*   *权力的游戏* - 2011年，TMDB评分8.5\n\n您对哪部剧比较感兴趣，或者想了解更多信息呢？",
    )
    assert result and result.get("success")


def test_send_medias_msg_success(telegram):
    """测试发送媒体列表消息成功"""
    # 创建模拟的媒体信息列表
    media1 = MediaInfo()
    media1.type = MediaType.MOVIE
    media1.title = "测试电影1"
    media1.year = "2023"
    media1.vote_average = 8.5
    media1.poster_path = "https://raw.githubusercontent.com/jxxghp/MoviePilot-Frontend/refs/heads/v2/public/logo.png"
    media1.tmdb_id=123123

    media2 = MediaInfo()
    media2.type = MediaType.TV
    media2.title = "测试电视剧1"
    media2.year = "2023"
    media2.vote_average = 9.0
    media2.poster_path = "https://raw.githubusercontent.com/jxxghp/MoviePilot-Frontend/refs/heads/v2/public/logo.png"

    medias = [media1, media2]

    result = telegram.send_medias_msg(
        medias=medias,
        title="推荐媒体列表"
    )

    assert result

def test_send_medias_msg_without_vote_average(telegram):
    """测试发送无评分的媒体列表消息"""
    # 创建模拟的媒体信息列表（无评分）
    media1 = MediaInfo()
    media1.type = MediaType.MOVIE
    media1.title = "测试电影1"
    media1.year = "2023"
    media1.poster_path = "https://raw.githubusercontent.com/jxxghp/MoviePilot-Frontend/refs/heads/v2/public/logo.png"
    media1.tmdb_id=123123
    medias = [media1]

    result = telegram.send_medias_msg(
        medias=medias,
        title="推荐媒体列表"
    )

    assert result

def test_send_medias_msg_with_link_and_buttons(telegram):
    """测试发送带链接和按钮的媒体列表消息"""
    media1 = MediaInfo()
    media1.type = MediaType.MOVIE
    media1.title = r"测试*-|\.电影1"
    media1.year = "2023"
    media1.vote_average = 8.5
    media1.poster_path = "https://raw.githubusercontent.com/jxxghp/MoviePilot-Frontend/refs/heads/v2/public/logo.png"
    media1.tmdb_id=123123

    medias = [media1]

    buttons = [[
        {"text": "测试按钮", "callback_data": "test_callback"}
    ]]

    result = telegram.send_medias_msg(
        medias=medias,
        title="推荐媒体列表",
        link="http://example.com",
        buttons=buttons
    )

    assert result



def test_send_torrents_msg_success(telegram):
    """测试发送种子列表消息成功"""
    # 创建模拟的种子信息
    media_info = MediaInfo()
    media_info.type = MediaType.TV
    media_info.title = "唐朝诡事录"
    media_info.year = "2025"
    media_info.poster_path = "https://raw.githubusercontent.com/jxxghp/MoviePilot-Frontend/refs/heads/v2/public/logo.png"

    torrent_info = TorrentInfo()
    torrent_info.site_name = r"测试*-|\.站点"
    torrent_info.title = "唐朝诡事录"
    torrent_info.description = "唐朝诡事录之长安3 / 唐朝诡事录3 / 唐朝诡事录 第三部 / 唐朝诡事录·长安 / 唐诡3 / Horror Stories of Tang Dynasty Ⅲ / Strange Legend of Tang Dynasty Ⅲ 第3季 第31-32集 | 主演: 杨旭文 杨志刚 郜思雯 [内封简繁英多国软字幕] 【去头尾广告纯享版】[非伪去头] *发现未去净的广告或片头片尾，奖励魔力1W"
    torrent_info.page_url = "http://example.com/torrent"
    torrent_info.size = 1024 * 1024 * 1024  # 1GB
    torrent_info.seeders = 10
    torrent_info.uploadvolumefactor = 1.0
    torrent_info.downloadvolumefactor = 0.0

    meta_info = MetaInfo(title="唐朝诡事录")

    context = Context()
    context.media_info = media_info
    context.torrent_info = torrent_info
    context.meta_info = meta_info

    torrents = [context]

    result = telegram.send_torrents_msg(
        torrents=torrents,
        title="种子列表"
    )

    assert result

def test_send_torrents_msg_with_link_and_buttons(telegram):
    """测试发送带链接和按钮的种子列表消息"""
    media_info = MediaInfo()
    media_info.type = MediaType.MOVIE
    media_info.title = "^测试电影~_测试_"
    media_info.year = "2023"
    media_info.poster_path = "https://raw.githubusercontent.com/jxxghp/MoviePilot-Frontend/refs/heads/v2/public/logo.png"

    torrent_info = TorrentInfo()
    torrent_info.site_name = "^测试~站点_测试_"
    torrent_info.title = "测试种子标题"
    torrent_info.description = "测试种子描述"
    torrent_info.page_url = "http://example.com/torrent"
    torrent_info.size = 1024 * 1024 * 1024  # 1GB
    torrent_info.seeders = 10
    torrent_info.uploadvolumefactor = 1.0
    torrent_info.downloadvolumefactor = 0.0

    meta_info = MetaInfo(title="测试种子标题")

    context = Context()
    context.media_info = media_info
    context.torrent_info = torrent_info
    context.meta_info = meta_info

    torrents = [context]

    buttons = [[
        {"text": "测试按钮", "callback_data": "test_callback"}
    ]]

    result = telegram.send_torrents_msg(
        torrents=torrents,
        title="种子列表",
        link="http://example.com",
        buttons=buttons
    )

    assert result

def test_send_msg_with_buttons_and_link(telegram):
    """测试发送带按钮和链接的消息"""
    buttons = [[
        {"text": "测试按钮", "callback_data": "test_callback"}
    ]]

    result = telegram.send_msg(
        title="测试标题",
        text="*测试内容*",
        link="http://example.com",
        buttons=buttons
    )

    # 验证返回值：send_msg 失败时返回 {"success": False}（非空字典），故显式断言 success
    assert result and result.get("success")

def test_send_msg_with_url_buttons(telegram):
    """测试发送带URL按钮的消息"""
    buttons = [[
        {"text": "URL按钮", "url": "http://example.com"}
    ]]

    result = telegram.send_msg(
        title="测试标题",
        text="测试内容",
        buttons=buttons
    )

    # 验证返回值：send_msg 失败时返回 {"success": False}（非空字典），故显式断言 success
    assert result and result.get("success")


def test_send_msg_markdown_escaping(telegram):
    """测试Markdown特殊字符转义"""
    result = telegram.send_msg(
        title="测试标题",
        text="_测试_||内容||"
    )

    # 验证返回值：send_msg 失败时返回 {"success": False}（非空字典），故显式断言 success
    assert result and result.get("success")
    send_kwargs = telegram.bot.send_message.call_args.kwargs
    assert send_kwargs["parse_mode"] == "MarkdownV2"
    assert send_kwargs["text"].startswith("*测试标题*\n")


def test_telegramify_current_fields_are_used_directly():
    """telegramify 对象直接使用当前 MarkdownV2 字段"""
    from telegramify_markdown.content import ContentTrace, File, Text

    text_item = Text(
        text="已转义_文本",
        entities=[],
        content_trace=ContentTrace(source_type="test"),
    )
    file_item = File(
        file_name="test.txt",
        file_data=b"test",
        caption_text="已转义_说明",
        caption_entities=[],
        content_trace=ContentTrace(source_type="test"),
    )

    with warnings.catch_warnings(record=True) as warning_records:
        warnings.simplefilter("always")
        assert Telegram._telegramify_item_text(text_item) == "已转义\\_文本"
        assert Telegram._telegramify_item_caption(file_item) == "已转义\\_说明"

    assert not warning_records


def test_send_msg_with_html_parse_mode_keeps_html(telegram):
    """HTML模式发送时应保留调用方传入的HTML内容，且不追加查看详情跳转链接"""
    result = telegram.send_msg(
        title="测试 <标题>",
        text="<blockquote>第一行</blockquote><b>加粗</b>",
        link="https://example.com/?a=1&b=2",
        parse_mode="HTML",
    )

    assert result and result.get("success")
    send_kwargs = telegram.bot.send_message.call_args.kwargs
    assert send_kwargs["parse_mode"] == "HTML"
    assert send_kwargs["text"] == (
        '<b>测试 &lt;标题&gt;</b>\n'
        '<blockquote>第一行</blockquote><b>加粗</b>'
    )
    assert "查看详情" not in send_kwargs["text"]


def test_telegram_module_passes_parse_mode_to_client():
    """模块发送通知时应透传消息指定的parse_mode"""
    module = TelegramModule()
    client = Mock()

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        module.post_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                title="HTML",
                text="<b>正文</b>",
                parse_mode="HTML",
            )
        )

    client.send_msg.assert_called_once()
    assert client.send_msg.call_args.kwargs["parse_mode"] == "HTML"


def test_telegram_module_plain_post_message_keeps_chat_without_editing_source_message():
    """普通通知应保留原会话目标，同时避免把来源消息 ID 当成编辑目标。"""
    module = TelegramModule()
    client = Mock()

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        module.post_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                title="任务回复",
                text="处理完成",
                original_message_id=123,
                original_chat_id="chat-a",
            )
        )

    client.send_msg.assert_called_once()
    kwargs = client.send_msg.call_args.kwargs
    assert kwargs["original_message_id"] is None
    assert kwargs["original_chat_id"] == "chat-a"


def test_telegram_module_passes_force_reply_to_client():
    """模块发送通知时应透传交互消息参数"""
    module = TelegramModule()
    client = Mock()
    buttons = [[{"text": "取消", "callback_data": "cancel"}]]

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        module.post_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                title="请输入目录",
                text="回复目录路径",
                force_reply=True,
                buttons=buttons,
                original_message_id=123,
                original_chat_id="chat-a",
            )
        )

    client.send_msg.assert_called_once()
    kwargs = client.send_msg.call_args.kwargs
    assert kwargs["force_reply"] is True
    assert kwargs["buttons"] == buttons
    assert kwargs["original_message_id"] == 123
    assert kwargs["original_chat_id"] == "chat-a"


def test_telegram_module_force_reply_sends_new_prompt_message():
    """无按钮 ForceReply 应保留原消息 ID，让 client 发新提示并 reply_to 原消息。"""
    module = TelegramModule()
    client = Mock()

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        module.post_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                title="请输入目录",
                text="回复目录路径",
                force_reply=True,
                original_message_id=123,
                original_chat_id="chat-a",
            )
        )

    client.send_msg.assert_called_once()
    kwargs = client.send_msg.call_args.kwargs
    assert kwargs["force_reply"] is True
    assert kwargs["buttons"] is None
    assert kwargs["original_message_id"] == 123
    assert kwargs["original_chat_id"] == "chat-a"


def test_telegram_module_direct_force_reply_sends_new_prompt_message():
    """direct message 的无按钮 ForceReply 同样保留原消息 ID，交给 client 发送新提示。"""
    module = TelegramModule()
    client = Mock()
    client.send_msg.return_value = {
        "success": True,
        "message_id": 456,
        "chat_id": "chat-a",
    }

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        response = module.send_direct_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                title="请输入目录",
                text="回复目录路径",
                force_reply=True,
                original_message_id=123,
                original_chat_id="chat-a",
            )
        )

    client.send_msg.assert_called_once()
    kwargs = client.send_msg.call_args.kwargs
    assert kwargs["force_reply"] is True
    assert "buttons" not in kwargs
    assert kwargs["original_message_id"] == 123
    assert kwargs["original_chat_id"] == "chat-a"
    assert response.message_id == 456


def test_telegram_module_direct_buttons_keep_new_message_behavior():
    """direct message 不透传原消息上下文，避免从发新消息变成编辑旧消息。"""
    module = TelegramModule()
    client = Mock()
    buttons = [[{"text": "确认", "callback_data": "confirm"}]]
    client.send_msg.return_value = {
        "success": True,
        "message_id": 456,
        "chat_id": "chat-a",
    }

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        response = module.send_direct_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                title="请选择",
                text="请选择一个操作",
                buttons=buttons,
                original_message_id=123,
                original_chat_id="chat-a",
            )
        )

    client.send_msg.assert_called_once()
    kwargs = client.send_msg.call_args.kwargs
    assert kwargs["buttons"] == buttons
    assert kwargs["original_message_id"] is None
    assert kwargs["original_chat_id"] is None
    assert response.message_id == 456


def test_telegram_module_plain_direct_message_keeps_userid_target():
    """普通 direct message 不使用 original_chat_id，避免把私聊消息发回原群聊。"""
    module = TelegramModule()
    client = Mock()
    client.send_msg.return_value = {
        "success": True,
        "message_id": 456,
        "chat_id": "10001",
    }

    with patch.object(
        module,
        "get_configs",
        return_value={"telegram-test": SimpleNamespace(name="telegram-test")},
    ), patch.object(
        module, "check_message", return_value=True
    ), patch.object(
        module, "get_instance", return_value=client
    ):
        response = module.send_direct_message(
            Notification(
                channel=MessageChannel.Telegram,
                source="telegram-test",
                userid="10001",
                title="普通通知",
                text="只发给用户",
                original_chat_id="group-1",
            )
        )

    client.send_msg.assert_called_once()
    kwargs = client.send_msg.call_args.kwargs
    assert kwargs["userid"] == "10001"
    assert kwargs["original_message_id"] is None
    assert kwargs["original_chat_id"] is None
    assert response.message_id == 456


def test_send_msg_with_force_reply_uses_force_reply_when_no_buttons(telegram):
    """无按钮时force_reply应生成Telegram ForceReply标记"""
    result = telegram.send_msg(
        title="请输入目录",
        text="回复目录路径",
        force_reply=True,
    )

    assert result and result.get("success")
    send_kwargs = telegram.bot.send_message.call_args.kwargs
    reply_markup = send_kwargs["reply_markup"]
    assert reply_markup.__class__.__name__ == "ForceReply"
    if hasattr(reply_markup, "to_dict"):
        assert reply_markup.to_dict()["force_reply"] is True
        assert reply_markup.to_dict().get("selective") is True
    else:
        assert getattr(reply_markup, "selective", None) is True


def test_send_msg_with_force_reply_keeps_inline_keyboard_when_buttons_exist(telegram):
    """按钮存在时force_reply不能覆盖InlineKeyboardMarkup"""
    result = telegram.send_msg(
        title="请选择目录",
        text="点击按钮选择",
        buttons=[[{"text": "默认", "callback_data": "default"}]],
        force_reply=True,
    )

    assert result and result.get("success")
    send_kwargs = telegram.bot.send_message.call_args.kwargs
    reply_markup = send_kwargs["reply_markup"]
    assert reply_markup.__class__.__name__ == "InlineKeyboardMarkup"


def test_send_msg_with_force_reply_and_original_message_sends_new_prompt(telegram):
    """编辑消息场景不能带ForceReply，应改为发送新的回复提示。"""
    result = telegram.send_msg(
        title="请输入关键词",
        text="回复节目关键词",
        force_reply=True,
        original_message_id=123,
        original_chat_id="group-1",
    )

    assert result and result.get("success")
    telegram.bot.edit_message_text.assert_not_called()
    send_kwargs = telegram.bot.send_message.call_args.kwargs
    assert send_kwargs["chat_id"] == "group-1"
    assert send_kwargs["reply_to_message_id"] == 123
    assert send_kwargs["reply_markup"].__class__.__name__ == "ForceReply"


def test_send_msg_new_direct_context_message_prefers_original_chat(telegram):
    """不编辑旧消息时，original_chat_id 仍用于把新消息发回原交互会话。"""
    result = telegram.send_msg(
        title="请输入关键词",
        text="回复节目关键词",
        userid="10001",
        original_chat_id="group-1",
    )

    assert result and result.get("success")
    telegram.bot.edit_message_text.assert_not_called()
    send_kwargs = telegram.bot.send_message.call_args.kwargs
    assert send_kwargs["chat_id"] == "group-1"
    assert "reply_to_message_id" not in send_kwargs


def test_edit_msg_falls_back_to_caption_when_original_message_has_no_text(telegram):
    """编辑图片消息时应在文本编辑失败后回退为 caption 编辑。"""
    telegram.bot.edit_message_text.side_effect = Exception(
        "Bad Request: there is no text in the message to edit"
    )

    result = telegram.edit_msg(
        chat_id="1051253579",
        message_id="110502",
        title="【真人快打2】请选择下载目录",
        text="1. 默认目录 (/volume1/Download/)\n2. 目录监控 (/volume1/Download/目录监控/)",
        buttons=[
            [
                {"text": "1", "callback_data": "media:f64b855a2be7:download-dir:1"},
                {"text": "2", "callback_data": "media:f64b855a2be7:download-dir:2"},
            ]
        ],
    )

    assert result is True
    telegram.bot.edit_message_text.assert_called_once()
    telegram.bot.edit_message_caption.assert_called_once()
    caption_kwargs = telegram.bot.edit_message_caption.call_args.kwargs
    assert caption_kwargs["chat_id"] == "1051253579"
    assert caption_kwargs["message_id"] == 110502
    assert "请选择下载目录" in caption_kwargs["caption"]
    assert caption_kwargs["reply_markup"] is not None


def test_edit_msg_with_html_parse_mode_keeps_html(telegram):
    """HTML模式编辑消息时应保留HTML内容"""
    result = telegram.edit_msg(
        chat_id="1051253579",
        message_id="110502",
        title="标题",
        text="<blockquote>请选择</blockquote>",
        parse_mode="HTML",
    )

    assert result is True
    edit_kwargs = telegram.bot.edit_message_text.call_args.kwargs
    assert edit_kwargs["parse_mode"] == "HTML"
    assert edit_kwargs["text"] == "<b>标题</b>\n<blockquote>请选择</blockquote>"


def test_edit_msg_treats_message_not_modified_as_success(telegram):
    """重复编辑相同内容时应视为成功，避免记录错误日志。"""
    telegram.bot.edit_message_text.side_effect = Exception(
        "Bad Request: message is not modified"
    )

    result = telegram.edit_msg(
        chat_id="1051253579",
        message_id="110502",
        title="测试标题",
        text="测试内容",
    )

    assert result is True
    telegram.bot.edit_message_text.assert_called_once()
    telegram.bot.edit_message_caption.assert_not_called()


def test_send_msg_edit_with_image_falls_back_to_text_when_image_url_unavailable(telegram):
    """编辑图片消息失败时应去掉图片并降级为文本编辑。"""
    telegram.bot.edit_message_media.side_effect = Exception(
        "Bad Request: failed to get HTTP URL content"
    )

    result = telegram.send_msg(
        title="测试标题",
        text="测试内容",
        image="https://example.com/poster.jpg",
        buttons=[[{"text": "确认", "callback_data": "confirm"}]],
        original_chat_id="1051253579",
        original_message_id=110502,
    )

    assert result == {
        "success": True,
        "message_id": 110502,
        "chat_id": "1051253579",
    }
    telegram.bot.edit_message_media.assert_called_once()
    telegram.bot.edit_message_text.assert_called_once()
    edit_kwargs = telegram.bot.edit_message_text.call_args.kwargs
    assert edit_kwargs["chat_id"] == "1051253579"
    assert edit_kwargs["message_id"] == 110502
    assert "测试标题" in edit_kwargs["text"]
    assert "测试内容" in edit_kwargs["text"]
    assert edit_kwargs["reply_markup"] is not None


def test_send_msg_retries_photo_network_failure_then_falls_back_to_text(telegram):
    """图片连续三次网络失败后应保留正文并降级为文本消息。"""
    telegram.bot.send_photo.side_effect = ConnectionError("network unavailable")
    telegram.bot.send_message.return_value = SimpleNamespace(
        message_id=18,
        chat=SimpleNamespace(id="fake_chat_id"),
    )

    with patch("app.utils.common.time.sleep") as retry_sleep:
        result = telegram.send_msg(
            title="测试标题",
            text="测试内容",
            image="https://example.com/poster.jpg",
        )

    assert result == {"success": True, "message_id": 18, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_photo.call_count == 3
    assert retry_sleep.call_count == 2
    telegram.bot.send_message.assert_called_once()
    assert "测试内容" in telegram.bot.send_message.call_args.kwargs["text"]


def test_send_msg_photo_retry_recovers_without_text_fallback(telegram):
    """图片在轻量重试内恢复时不得重复发送文本通知。"""
    telegram.bot.send_photo.side_effect = [
        ConnectionError("network unavailable"),
        ConnectionError("network unavailable"),
        SimpleNamespace(message_id=19, chat=SimpleNamespace(id="fake_chat_id")),
    ]

    with patch("app.utils.common.time.sleep"):
        result = telegram.send_msg(
            title="测试标题",
            text="测试内容",
            image="https://example.com/poster.jpg",
        )

    assert result == {"success": True, "message_id": 19, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_photo.call_count == 3
    telegram.bot.send_message.assert_not_called()


@pytest.mark.parametrize("parse_mode", ["HTML", "MarkdownV2"])
def test_send_long_msg_photo_failure_falls_back_without_losing_text(telegram, parse_mode):
    """长通知的图片重试耗尽后应按原格式完整发送文本分段。"""
    telegram.bot.send_photo.side_effect = ConnectionError("network unavailable")
    telegram.bot.send_message.return_value = SimpleNamespace(
        message_id=20,
        chat=SimpleNamespace(id="fake_chat_id"),
    )

    with patch("app.utils.common.time.sleep"):
        result = telegram.send_msg(
            title="",
            text="完整通知内容" * 800,
            image="https://example.com/poster.jpg",
            parse_mode=parse_mode,
        )

    assert result == {"success": True, "message_id": 20, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_photo.call_count == 3
    assert telegram.bot.send_message.call_count >= 1
    assert all(
        call.kwargs["text"] for call in telegram.bot.send_message.call_args_list
    )


def test_send_msg_recovers_after_bounded_429_cooldown(telegram):
    """最终发送遇到预算内的 Telegram 429 时，应按 retry_after 冷却等待并恢复投递。"""
    rate_limit_err = RuntimeError("Error code: 429. Description: Too Many Requests: retry after 5")
    telegram.bot.send_message.side_effect = [
        rate_limit_err,
        SimpleNamespace(message_id=31, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    now = [100.0]
    slept = []

    def fake_sleep(seconds):
        slept.append(seconds)
        now[0] += seconds

    with patch("app.modules.telegram.telegram.time.monotonic", side_effect=lambda: now[0]), \
            patch("app.modules.telegram.telegram.time.sleep", side_effect=fake_sleep):
        result = telegram.send_msg(title="标题", text="最终回复内容")

    assert result == {"success": True, "message_id": 31, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_message.call_count == 2
    assert slept == [5.0]


def test_send_msg_aborts_when_429_retry_after_exceeds_budget(telegram):
    """Telegram 429 的 retry_after 超出有界等待上限时，必须立即放弃而不得无界阻塞。"""
    rate_limit_err = RuntimeError("Error code: 429. Description: Too Many Requests: retry after 120")
    telegram.bot.send_message.side_effect = rate_limit_err
    slept = []

    with patch("app.modules.telegram.telegram.time.monotonic", return_value=100.0), \
            patch("app.modules.telegram.telegram.time.sleep", side_effect=slept.append):
        result = telegram.send_msg(title="标题", text="超长冷却不阻塞")

    assert result == {"success": False}
    assert telegram.bot.send_message.call_count == 1
    assert slept == []


def test_send_long_html_msg_resumes_only_unsent_chunks_after_429(telegram):
    """长消息分块发送中途遇到 429 冷却恢复后，仅续发未发送分块，不得重发已成功分块。"""
    rate_limit_err = RuntimeError("Error code: 429. Description: Too Many Requests: retry after 3")
    sent_texts = []

    def fake_send_message(**kwargs):
        if len(sent_texts) == 1 and not getattr(fake_send_message, "failed_once", False):
            fake_send_message.failed_once = True
            raise rate_limit_err
        sent_texts.append(kwargs["text"])
        return SimpleNamespace(message_id=40 + len(sent_texts), chat=SimpleNamespace(id="fake_chat_id"))

    telegram.bot.send_message.side_effect = fake_send_message
    now = [200.0]
    slept = []

    def fake_sleep(seconds):
        slept.append(seconds)
        now[0] += seconds

    long_html = ("A" * 3000) + "\n" + ("B" * 3000)
    with patch("app.modules.telegram.telegram.time.monotonic", side_effect=lambda: now[0]), \
            patch("app.modules.telegram.telegram.time.sleep", side_effect=fake_sleep):
        result = telegram.send_msg(title="", text=long_html, parse_mode="HTML")

    assert result["success"] is True
    assert len(sent_texts) == 2
    assert slept == [3.0]


def test_edit_msg_recovers_after_bounded_429_cooldown(telegram):
    """编辑消息遇到预算内 429 冷却时，应等待冷却结束并恢复编辑成功。"""
    rate_limit_err = RuntimeError("Error code: 429. Description: Too Many Requests: retry after 4")
    telegram.bot.edit_message_text.side_effect = [rate_limit_err, True]
    now = [300.0]
    slept = []

    def fake_sleep(seconds):
        slept.append(seconds)
        now[0] += seconds

    with patch("app.modules.telegram.telegram.time.monotonic", side_effect=lambda: now[0]), \
            patch("app.modules.telegram.telegram.time.sleep", side_effect=fake_sleep):
        ok = telegram.send_msg(
            title="更新标题",
            text="更新内容",
            original_message_id=55,
            original_chat_id="fake_chat_id",
        )

    assert ok == {"success": True, "message_id": 55, "chat_id": "fake_chat_id"}
    assert telegram.bot.edit_message_text.call_count == 2
    assert slept == [4.0]


# ---------------------------------------------------------------------------
# 审计修复回归测试（P0-5 / P1-9..12,14..16 / P2-9,10）
# ---------------------------------------------------------------------------


def test_p0_classic_send_downgrades_extended_buttons_for_msg_medias_torrents(telegram):
    """P0-5：经典 send_msg（纯文本/带图/长消息）、send_medias_msg、send_torrents_msg 遇旧 API 400 扩展按钮拒收应立即剥离重试。"""
    ext_buttons = [
        [
            {"text": "主操作", "callback_data": "op:1", "style": "primary"},
            {"text": "复制", "copy_text": {"text": "42"}, "callback_data": "op:copy"},
            {"text": "页码", "disabled": True},
        ]
    ]
    btn_err = RuntimeError("Bad Request: BUTTON_STYLE_INVALID inline keyboard button")

    # 1) 纯文本短消息：首轮被拒立即降级重发，不触发 @retry sleep
    telegram.bot.send_message.side_effect = [
        btn_err,
        SimpleNamespace(message_id=101, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    with patch("app.utils.common.time.sleep") as retry_sleep:
        res = telegram.send_msg(title="标题", text="内容", buttons=ext_buttons)
    assert res == {"success": True, "message_id": 101, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_message.call_count == 2
    retry_sleep.assert_not_called()
    degraded_markup = telegram.bot.send_message.call_args_list[1].kwargs["reply_markup"]
    degraded_dict = degraded_markup.to_dict()["inline_keyboard"]
    assert all("style" not in b and "copy_text" not in b and "disabled" not in b for row in degraded_dict for b in row)
    assert [b["text"] for b in degraded_dict[0]] == ["主操作", "复制"]
    assert degraded_dict[0][1]["callback_data"] == "op:copy"

    # 2) 带图短消息：按钮被拒时保留图片（不误走纯文本降级），剥离按钮后仍经 send_photo 成功
    telegram.bot.send_photo.reset_mock()
    telegram.bot.send_message.reset_mock()
    telegram.bot.send_photo.side_effect = [
        btn_err,
        SimpleNamespace(message_id=102, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    res_photo = telegram.send_msg(
        title="带图标题",
        text="带图正文",
        image="https://example.com/poster.jpg",
        buttons=ext_buttons,
    )
    assert res_photo == {"success": True, "message_id": 102, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_photo.call_count == 2
    telegram.bot.send_message.assert_not_called()

    # 3) 全部按钮仅含 disabled（降级后无剩余按钮）时 reply_markup 应退化为 None 正常发出
    telegram.bot.send_message.reset_mock()
    telegram.bot.send_message.side_effect = [
        btn_err,
        SimpleNamespace(message_id=103, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    res_empty_btn = telegram.send_msg(
        title="仅禁用按钮",
        text="正文",
        buttons=[[{"text": "不可点", "disabled": True}]],
    )
    assert res_empty_btn == {"success": True, "message_id": 103, "chat_id": "fake_chat_id"}
    assert telegram.bot.send_message.call_args_list[1].kwargs["reply_markup"] is None

    # 4) 长 HTML 消息扩展按钮降级
    telegram.bot.send_message.reset_mock()
    telegram.bot.send_message.side_effect = [
        btn_err,
        SimpleNamespace(message_id=104, chat=SimpleNamespace(id="fake_chat_id")),
        SimpleNamespace(message_id=105, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    long_html = ("A" * 3000) + "\n" + ("B" * 3000)
    res_long = telegram.send_msg(title="", text=long_html, parse_mode="HTML", buttons=ext_buttons)
    assert res_long and res_long["success"] is True
    assert telegram.bot.send_message.call_count == 3

    # 5) send_medias_msg 与 send_torrents_msg 同样具备扩展按钮降级闭环
    telegram.bot.send_photo.reset_mock()
    telegram.bot.send_photo.side_effect = [
        btn_err,
        SimpleNamespace(message_id=106, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    media = MediaInfo(type=MediaType.MOVIE, title="示例影片", year="2025", poster_path="https://example.com/p.jpg")
    assert telegram.send_medias_msg(medias=[media], title="媒体列表", buttons=ext_buttons)

    telegram.bot.send_photo.reset_mock()
    telegram.bot.send_photo.side_effect = [
        btn_err,
        SimpleNamespace(message_id=107, chat=SimpleNamespace(id="fake_chat_id")),
    ]
    torrent = TorrentInfo(
        site_name="示例站点",
        title="Sample.Movie.2025.2160p.WEB-DL-Demo",
        page_url="https://example.com/t/1",
        size=1024**3,
        seeders=10,
    )
    ctx = Context(media_info=media, torrent_info=torrent, meta_info=MetaInfo(torrent.title))
    assert telegram.send_torrents_msg(torrents=[ctx], title="资源列表", buttons=ext_buttons)


def test_p1_telebot_api_http_exception_result_attribute_handling(telegram):
    """P1-11：ApiHTTPException 的响应对象位于 err.result；非 JSON 404/501 应触发熔断，非 JSON 429 应提取 Retry-After。"""
    from telebot.apihelper import ApiHTTPException
    from app.modules.telegram.telegram import (
        _extract_retry_after_seconds,
        _is_rate_limit_error,
        _is_rich_method_unsupported_error,
    )

    resp_404 = SimpleNamespace(status_code=404, reason="Not Found", text="<html>404</html>", headers={})
    resp_501 = SimpleNamespace(status_code=501, reason="Not Implemented", text="<html>501</html>", headers={})
    resp_429 = SimpleNamespace(
        status_code=429,
        reason="Too Many Requests",
        text="<html>rate limited</html>",
        headers={"Retry-After": "17"},
    )

    err_404 = ApiHTTPException("sendRichMessage", resp_404)
    err_501 = ApiHTTPException("sendRichMessage", resp_501)
    err_429 = ApiHTTPException("sendMessage", resp_429)

    assert not hasattr(err_404, "response")
    assert _is_rich_method_unsupported_error(err_404) is True
    assert _is_rich_method_unsupported_error(err_501) is True
    assert _is_rate_limit_error(err_429) is True
    assert _extract_retry_after_seconds(err_429) == 17.0

    # 验证非 JSON 404 真正触发 600s Rich 熔断冷却
    telegram._rich_message_enabled = True
    telegram._rich_message_disabled_until = 0.0
    telegram.bot.send_message.return_value = SimpleNamespace(
        message_id=201, chat=SimpleNamespace(id="fake_chat_id")
    )
    with patch.object(telegram, "_call_telegram_api", side_effect=err_404) as api_mock:
        r1 = telegram.send_msg(title="测试1", text="正文1")
        r2 = telegram.send_msg(title="测试2", text="正文2")
    assert r1["success"] is True and r2["success"] is True
    assert api_mock.call_count == 1
    assert telegram._rich_message_disabled_until > 0.0


def test_p1_custom_api_url_preserves_reverse_proxy_subpath():
    """P1-12：Telegram.__init__ 应保留 API_URL 中的反向代理子路径（兼容带/不带尾斜杠）。"""
    from app.modules.telegram.telegram import _resolve_transport_request

    for raw_url in (
        "https://proxy.example.com/tg-api",
        "https://proxy.example.com/tg-api/",
    ):
        with patch("app.modules.telegram.telegram.TeleBot") as mock_telebot_cls:
            bot = MagicMock()
            bot.get_me.return_value = MagicMock(username="proxy_bot")
            bot.infinity_polling = lambda *args, **kwargs: None
            mock_telebot_cls.return_value = bot
            tg = Telegram(
                TELEGRAM_TOKEN="999:proxy_tok",
                TELEGRAM_CHAT_ID="10001",
                API_URL=raw_url,
            )
            try:
                assert tg._api_url == "https://proxy.example.com/tg-api/bot{0}/{1}"
                assert tg._file_url == "https://proxy.example.com/tg-api/file/bot{0}/{1}"
                resolved_url, resolved_proxy = _resolve_transport_request(
                    "https://api.telegram.org/bot999:proxy_tok/sendMessage",
                    {"https": "http://127.0.0.1:7890"},
                )
                assert resolved_url == "https://proxy.example.com/tg-api/bot999:proxy_tok/sendMessage"
                assert resolved_proxy is None
            finally:
                tg.stop()


def test_p1_rich_send_stacks_button_media_downgrade_and_persists_across_429(telegram):
    """P1-14：_send_rich_payload 应允许扩展按钮降级与去图重试叠加，且去图写回 segments 防止 429 重入又带图。"""
    telegram._rich_message_enabled = True
    calls = []

    def fake_api(method_name, payload, files=None):
        calls.append((method_name, json.loads(json.dumps(payload)), files))
        step = len(calls)
        if step == 1:
            raise RuntimeError("Bad Request: BUTTON_STYLE_INVALID")
        if step == 2:
            raise RuntimeError("Bad Request: PHOTO_INVALID_DIMENSIONS")
        if step == 3:
            raise RuntimeError("Error code: 429. Description: Too Many Requests: retry after 2")
        return {"message_id": 301, "chat": {"id": "fake_chat_id"}}

    now = [500.0]

    def fake_sleep(sec):
        now[0] += sec

    with patch.object(telegram, "_call_telegram_api", side_effect=fake_api), \
            patch("app.modules.telegram.telegram.time.monotonic", side_effect=lambda: now[0]), \
            patch("app.modules.telegram.telegram.time.sleep", side_effect=fake_sleep):
        sent, fallback = telegram._send_rich_payload(
            chat_id="fake_chat_id",
            rich_message={
                "html": '<img src="tg://photo?id=cover"/>\n<p>正文内容</p>',
                "media": [{"id": "cover", "media": {"type": "photo", "media": "attach://cover"}}],
            },
            files={"cover": ("cover.png", b"\x89PNG\r\n\x1a\n", "image/png")},
            buttons=[[{"text": "确认", "callback_data": "ok", "style": "primary"}]],
        )

    assert fallback is False and sent.message_id == 301
    assert len(calls) == 4
    # 第 2 次已剥离 style="primary" 但仍保留图片尝试
    assert 'style="primary"' not in calls[1][1]["rich_message"]["html"]
    assert calls[1][2] is not None
    # 第 3 次已去图且无 media
    assert calls[2][2] is None
    assert "media" not in calls[2][1]["rich_message"]
    assert "<img" not in calls[2][1]["rich_message"]["html"]
    # 第 4 次（429 冷却恢复重入）仍保持去图与已降级按钮状态，绝不重新带图
    assert calls[3][2] is None
    assert "media" not in calls[3][1]["rich_message"]
    assert "<img" not in calls[3][1]["rich_message"]["html"]
    assert 'style="primary"' not in calls[3][1]["rich_message"]["html"]


def test_p1_rich_edit_downgrades_inline_tg_button_and_classic_edit_falls_back_on_photo_rights(telegram):
    """P1-14：_edit_rich_payload 应同步剥离正文内嵌 <tg-button style>；__edit_message 带图权限/无图转有图错误应降级文本编辑。"""
    telegram._rich_message_enabled = True
    edit_calls = []

    def fake_edit_api(method_name, payload, files=None):
        edit_calls.append((method_name, json.loads(json.dumps(payload)), files))
        if len(edit_calls) == 1:
            raise RuntimeError("Bad Request: BUTTON_STYLE_INVALID")
        return True

    inline_table_html = (
        '<table bordered striped compact>'
        '<tr><td><tg-button type="callback_data" style="link" data="sites:r1:detail:1">示例站点</tg-button></td></tr>'
        '</table>'
    )
    with patch.object(telegram, "_call_telegram_api", side_effect=fake_edit_api):
        ok, fallback = telegram._edit_rich_payload(
            chat_id="10001",
            message_id=88,
            rich_message={"html": inline_table_html},
            buttons=None,
        )
    assert ok is True and fallback is False
    assert len(edit_calls) == 2
    assert 'style="link"' not in edit_calls[1][1]["rich_message"]["html"]
    assert '<tg-button type="callback_data" data="sites:r1:detail:1">示例站点</tg-button>' in edit_calls[1][1]["rich_message"]["html"]

    # 经典 __edit_message：无图转有图 / 无发图权限错误应优雅降级为文本编辑
    telegram._rich_message_enabled = False
    for err_msg in (
        "Bad Request: there is no media in the message to edit",
        "Forbidden: not enough rights to send photos to the chat",
    ):
        telegram.bot.edit_message_media.reset_mock()
        telegram.bot.edit_message_text.reset_mock()
        telegram.bot.edit_message_media.side_effect = RuntimeError(err_msg)
        res = telegram.edit_msg(
            chat_id="10001",
            message_id=89,
            title="详情",
            text="正文",
            image="https://example.com/poster.jpg",
        )
        assert res is True
        telegram.bot.edit_message_media.assert_called_once()
        telegram.bot.edit_message_text.assert_called_once()

    # 不可恢复错误（message to edit not found）不重复尝试文本编辑
    telegram.bot.edit_message_media.reset_mock()
    telegram.bot.edit_message_text.reset_mock()
    telegram.bot.edit_message_media.side_effect = RuntimeError("Bad Request: message to edit not found")
    res_unrec = telegram.edit_msg(
        chat_id="10001",
        message_id=90,
        title="详情",
        text="正文",
        image="https://example.com/poster.jpg",
    )
    assert res_unrec is False
    telegram.bot.edit_message_text.assert_not_called()


def test_p1_downgrade_rich_buttons_in_segment_no_cross_segment_duplication():
    """P1-14：跨段包含 <tg-button-row> 降级时，仅原地降级各自按钮，不得向每个分段重复插入整套按钮。"""
    from app.modules.telegram.rich import downgrade_rich_buttons_in_segment

    buttons = [
        [{"text": "操作A", "callback_data": "cb:a", "style": "primary"}],
        [
            {"text": "复制ID", "copy_text": {"text": "499"}, "callback_data": "cb:copy"},
            {"text": "禁用", "disabled": True},
        ],
    ]
    seg0 = {
        "html": (
            '<p>前半段</p>\n'
            '<tg-button-row><tg-button type="callback_data" style="primary" data="cb:a">操作A</tg-button></tg-button-row>'
        )
    }
    seg1 = {
        "html": (
            '<p>后半段</p>\n'
            '<tg-button-row>'
            '<tg-button type="copy_text" text="499">复制ID</tg-button>'
            '<tg-button type="disabled">禁用</tg-button>'
            '</tg-button-row>'
        )
    }
    out0 = downgrade_rich_buttons_in_segment(seg0, buttons)["html"]
    out1 = downgrade_rich_buttons_in_segment(seg1, buttons)["html"]

    assert 'data="cb:a"' in out0 and 'data="cb:copy"' not in out0
    assert 'style="primary"' not in out0
    assert 'data="cb:copy"' in out1 and 'data="cb:a"' not in out1
    assert 'type="disabled"' not in out1 and 'type="copy_text"' not in out1


def test_p1_downgrade_rich_html_handles_nested_lists_blockquotes_and_unknown_tags():
    """P1-15：downgrade_rich_html_to_legacy_html 应展平嵌套列表、剥离嵌套 blockquote 及残留非白名单标签。"""
    from app.modules.telegram.rich import (
        _LEGACY_HTML_ALLOWED_TAGS,
        downgrade_rich_html_to_legacy_html,
    )
    import re

    nested_html = (
        "<div><section>"
        "<ul>"
        "<li>一级A<ul><li>二级A1<ol><li>三级1</li><li>三级2</li></ol></li><li>二级A2</li></ul></li>"
        "<li>一级B</li>"
        "</ul>"
        "<details><summary>折叠摘要</summary>"
        "<blockquote>内层引用</blockquote>"
        "<aside>内层边注</aside>"
        "</details>"
        "<custom-widget data-x='1'><span>自定义文本</span></custom-widget>"
        "</section></div>"
    )
    legacy = downgrade_rich_html_to_legacy_html(nested_html)

    # 所有输出标签必须 100% 落在经典 Telegram HTML 白名单内
    found_tags = {
        m.group(1).lower()
        for m in re.finditer(r"</?([a-zA-Z][a-zA-Z0-9-]*)\b[^>]*>", legacy)
    }
    assert found_tags <= _LEGACY_HTML_ALLOWED_TAGS
    # 不得存在嵌套 blockquote（深度始终 <= 1）
    depth = 0
    for m in re.finditer(r"</?blockquote\b[^>]*>", legacy, flags=re.IGNORECASE):
        depth += -1 if m.group(0).startswith("</") else 1
        assert 0 <= depth <= 1
    assert depth == 0
    assert "• 一级A" in legacy and "二级A1" in legacy and "1. 三级1" in legacy and "• 一级B" in legacy
    assert "<b>折叠摘要</b>" in legacy and "内层引用" in legacy and "内层边注" in legacy
    assert "自定义文本" in legacy


def test_p1_classic_medias_and_torrents_null_safety_and_html_escaping(telegram):
    """P1-16：经典 send_medias_msg / send_torrents_msg 应对空字段与 HTML 特殊字符做好防护与回退。"""
    media = MediaInfo()
    media.type = None
    media.title = "测试 <电影 & 剧集>"
    media.year = "2025"
    media.detail_link = None
    media.poster_path = None

    ok_media = telegram.send_medias_msg(medias=[media], title="搜索 <结果>", parse_mode="HTML")
    assert ok_media
    sent_media_html = telegram.bot.send_message.call_args.kwargs["text"]
    assert "测试 &lt;电影 &amp; 剧集&gt;" in sent_media_html
    assert "类型：-" in sent_media_html
    assert '<a href="None">' not in sent_media_html

    telegram.bot.send_message.reset_mock()
    torrent = TorrentInfo()
    torrent.site_name = None
    torrent.title = "仅标题 <无规格&测试>"
    torrent.description = ""
    torrent.page_url = None
    torrent.size = 0
    torrent.seeders = None
    torrent.uploadvolumefactor = 1.0
    torrent.downloadvolumefactor = 1.0
    # 强制构造 MetaInfo 规格全空，验证回退 torrent.title
    empty_meta = SimpleNamespace(
        season_episode="", resource_term="", video_term="", release_group=""
    )
    ctx = Context(media_info=None, torrent_info=torrent, meta_info=empty_meta)
    with patch("app.modules.telegram.telegram.MetaInfo", return_value=empty_meta):
        ok_torrent = telegram.send_torrents_msg(torrents=[ctx], title="种子 <列表>", parse_mode="HTML")
    assert ok_torrent
    sent_torrent_html = telegram.bot.send_message.call_args.kwargs["text"]
    assert "【-】" in sent_torrent_html
    assert "仅标题 &lt;无规格&amp;测试&gt;" in sent_torrent_html
    assert "0↑" in sent_torrent_html
    assert "  " not in sent_torrent_html


def test_p1_rich_no_headings_and_no_blockquote_in_kv_or_md_table():
    """P1-9 & P1-10：render_title_html / _render_markdown_title 禁用 h3/h6/###；KV 导语与表格操作提示禁用 blockquote。"""
    from app.modules.telegram.rich import build_rich_message, render_title_html

    assert render_title_html("单行标题") == "<p><b>单行标题</b></p>"
    multi_title = render_title_html("眉标\n主标题\n附注")
    assert "<h3" not in multi_title and "<h6" not in multi_title
    assert "<p><b>眉标</b><br><b>主标题</b><br>附注</p>" == multi_title

    md_payload, _ = build_rich_message(
        title="眉标\nAI 报告",
        text="## 章节\n- 条目一\n- 条目二",
    )
    assert "### " not in md_payload["markdown"] and "###### " not in md_payload["markdown"]
    assert "**眉标**" in md_payload["markdown"] and "**AI 报告**" in md_payload["markdown"]

    kv_payload, _ = build_rich_message(
        title="下载通知",
        text="这是一行导语提示\n站点：示例站点\n大小：10G",
    )
    assert "<blockquote>" not in kv_payload["html"]
    assert "<p>📌 这是一行导语提示</p>" in kv_payload["html"]

    table_payload, _ = build_rich_message(
        title="订阅管理",
        text="| ID | 名称 |\n| --- | --- |\n| 1 | 示例剧集 |\n\n当前操作：搜索订阅，请输入 ID。",
    )
    assert "<blockquote>" not in table_payload["html"]
    assert "<p>🧭 <b>当前操作：</b>搜索订阅，请输入 ID。</p>" in table_payload["html"]


def test_p2_long_markdown_and_rich_splitting_boundaries():
    """P2-10：带图长 MDV2 后续段按 4096 切分且不截断转义符；Rich Markdown 不劈断围栏；后置封面图不丢 media。"""
    from telegramify_markdown.content import ContentTrace, File
    from app.modules.telegram.rich import split_rich_message_payload

    # 1) 带图长 MDV2：6500 字多行正文仅首段 <= 1024，后续纯文本段按 4096 切分（<= 4 段，而非被 1024 切碎成 7+ 段）
    long_md = "\n".join(f"第 {i:02d} 行说明内容：{'测试文本' * 15}" for i in range(90))
    segs = Telegram._build_long_markdown_segments(long_md, has_image=True)
    assert segs[0][0] == "photo"
    assert len(segs[0][2]) <= 1024
    text_segs = [s for s in segs[1:] if s[0] == "text"]
    assert len(text_segs) <= 3
    assert any(len(s[2]) > 1500 for s in text_segs)
    assert all(len(s[2]) <= 4096 for s in text_segs)

    # 2) FILE caption 在 1024 边界落于反斜杠转义符时不截断 `\`
    tricky_caption = ("a" * 1023) + "_" + "tail"
    file_item = File(
        file_name="demo.txt",
        file_data=b"abc",
        caption_text=tricky_caption,
        caption_entities=[],
        content_trace=ContentTrace(source_type="test"),
    )
    with patch("app.modules.telegram.telegram.telegramify", return_value=[file_item]):
        file_segs = Telegram._build_long_markdown_segments("dummy", has_image=False)
    assert len(file_segs) == 1
    file_caption = file_segs[0][2]
    assert len(file_caption) <= 1024
    assert not file_caption.endswith("\\")

    # 3) Rich Markdown 切分：不劈断代码围栏，超长单代码块自动成对闭合/重开
    md_with_fence = (
        "前置说明：" + ("甲" * 180) + "\n\n"
        "```python\n"
        + "\n".join(f"print({i})" for i in range(15))
        + "\n```\n\n"
        "结尾说明"
    )
    fence_segs = split_rich_message_payload({"markdown": md_with_fence}, max_chars=260)
    assert len(fence_segs) >= 2
    for seg_payload, _ in fence_segs:
        md_chunk = seg_payload["markdown"]
        assert len(md_chunk) <= 260
        assert md_chunk.count("```") % 2 == 0

    huge_code_md = "```json\n" + "\n".join(f'{{"k{i}": "vvvvvvvvvvvvvvvvvv"}}' for i in range(40)) + "\n```"
    huge_segs = split_rich_message_payload({"markdown": huge_code_md}, max_chars=280)
    assert len(huge_segs) >= 4
    for seg_payload, _ in huge_segs:
        md_chunk = seg_payload["markdown"]
        assert len(md_chunk) <= 280
        assert md_chunk.count("```") % 2 == 0
        assert md_chunk.startswith("```json\n")

    # 4) rich_html 中 <img src="tg://photo?id=cover"/> 位于后段时，media 与 files 精准跟随该后段
    trailing_cover_html = (
        "".join(f"<p>段落 {i}：{'B' * 120}</p>\n" for i in range(10))
        + '<img src="tg://photo?id=cover"/>'
    )
    cover_files = {"cover": ("cover.png", b"\x89PNG\r\n\x1a\n", "image/png")}
    trailing_payload = {
        "html": trailing_cover_html,
        "media": [{"id": "cover", "media": {"type": "photo", "media": "attach://cover"}}],
    }
    trailing_segs = split_rich_message_payload(trailing_payload, cover_files, max_chars=500)
    assert len(trailing_segs) >= 3
    assert "media" not in trailing_segs[0][0] and trailing_segs[0][1] is None
    assert trailing_segs[-1][0].get("media") == trailing_payload["media"]
    assert trailing_segs[-1][1] is cover_files


def test_p1_p2_interaction_panels_no_blockquote_and_respect_rich_toggle(monkeypatch):
    """P1-10 & P2-9：下载/站点/订阅交互面板彻底消除 blockquote，并在关闭 TELEGRAM_RICH_MESSAGE 时隐藏可点管理页脚。"""
    from app.chain import _subscribe_interaction
    from app.chain.download import DownloadChain, download_interaction_manager
    from app.chain.site import SiteChain, site_interaction_manager
    from app.helper.interaction import SlashInteractionManager
    from app.schemas import DownloaderTorrent, NotificationConf

    tg_off_conf = NotificationConf(
        name="tg-classic",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "1:a", "TELEGRAM_CHAT_ID": "100", "TELEGRAM_RICH_MESSAGE": False},
    )
    tg_on_conf = NotificationConf(
        name="tg-rich",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "2:b", "TELEGRAM_CHAT_ID": "100", "TELEGRAM_RICH_MESSAGE": True},
    )

    with patch("app.helper.service.ServiceConfigHelper.get_notification_configs", return_value=[tg_off_conf, tg_on_conf]):
        # 1) /sites 面板：Rich 开启无 blockquote 且带「点击站点名可管理」，关闭则隐藏页脚且不发 Rich HTML
        site_store = [
            SimpleNamespace(
                id=1, name="示例站点", is_active=True, cookie="c=1", render=False,
                domain="example.com", url="https://example.com",
            )
        ]
        monkeypatch.setattr("app.chain.site.SiteOper", lambda: SimpleNamespace(list=lambda: site_store))
        site_msgs = []
        monkeypatch.setattr("app.chain.site.update_or_post_message", lambda **kw: site_msgs.append(SimpleNamespace(**kw)))
        site_interaction_manager.clear()
        site_chain = SiteChain.__new__(SiteChain)
        site_chain._button_page_size = 6
        site_chain._text_page_size = 10
        req_site = site_interaction_manager.create_or_replace("u1", "/sites", MessageChannel.Telegram, "tg-rich", "u")
        req_site.awaiting_input = "enable"
        site_chain._render_site_interaction(req_site, MessageChannel.Telegram, "tg-rich", "u1", "u", notice="操作成功")
        assert site_msgs[-1].parse_mode == "HTML"
        assert "<blockquote>" not in site_msgs[-1].text
        assert "点击站点名可管理" in site_msgs[-1].text

        site_chain._render_site_interaction(req_site, MessageChannel.Telegram, "tg-classic", "u1", "u", notice="操作成功")
        assert site_msgs[-1].parse_mode is None
        assert "点击站点名可管理" not in site_msgs[-1].text
        assert "<table" not in site_msgs[-1].text
        site_interaction_manager.clear()

        # 2) /subscribes 面板：Rich 开启无 blockquote（列表/详情/未绑定）且带「点击名称可管理」，关闭则隐藏
        sub_item = SimpleNamespace(
            id=10, name="示例剧集", year="2025", type=MediaType.TV.value, season=1,
            total_episode=12, lack_episode=2, state="R", username="u", best_version=0,
            backdrop=None, poster=None, description=None, include=None, exclude=None,
            quality=None, resolution=None, effect=None, keyword=None, last_update=None,
        )
        sub_oper_cls = lambda: SimpleNamespace(list=lambda: [sub_item], list_by_username=lambda _u: [sub_item])
        user_oper_cls = lambda: SimpleNamespace(
            get_name=lambda **kw: "u" if str(kw.get("telegram_userid")) == "u1" else None,
            get_by_name=lambda n: SimpleNamespace(name="u", is_superuser=True, is_active=True, settings={}) if n == "u" else None,
            list=lambda: [],
        )
        monkeypatch.setattr(_subscribe_interaction, "ServiceConfigHelper", SimpleNamespace(get_notification_configs=lambda: [tg_off_conf, tg_on_conf]))
        monkeypatch.setattr(_subscribe_interaction.settings, "SUPERUSER", "u")
        sub_msgs = []
        monkeypatch.setattr(_subscribe_interaction, "update_or_post_message", lambda **kw: sub_msgs.append(SimpleNamespace(**kw)))
        sub_mgr = SlashInteractionManager()
        req_sub = sub_mgr.create_or_replace("u1", "/subscribes", MessageChannel.Telegram, "tg-rich", "u")
        req_sub.awaiting_input = "search"
        _subscribe_interaction.render_subscribe_interaction(
            SimpleNamespace(), req_sub, MessageChannel.Telegram, "tg-rich", "u1", "u",
            subscribe_oper_cls=sub_oper_cls, user_oper_cls=user_oper_cls, notice="已刷新",
        )
        assert sub_msgs[-1].parse_mode == "HTML"
        assert "<blockquote>" not in sub_msgs[-1].text
        assert "点击名称可管理" in sub_msgs[-1].text

        # 未绑定提示与详情确认删除同样无 blockquote
        _subscribe_interaction.render_subscribe_interaction(
            SimpleNamespace(), req_sub, MessageChannel.Telegram, "tg-rich", "unbound_id", "guest",
            subscribe_oper_cls=sub_oper_cls, user_oper_cls=user_oper_cls,
        )
        assert "<blockquote>" not in sub_msgs[-1].text
        _subscribe_interaction.render_subscribe_detail(
            SimpleNamespace(), req_sub, sub_item, MessageChannel.Telegram, "tg-rich", "u1", "u",
            notice="状态已更新", confirm_delete=True,
        )
        assert "<blockquote>" not in sub_msgs[-1].text

        # 关闭 Rich Message 后不渲染「点击名称可管理」页脚
        _subscribe_interaction.render_subscribe_interaction(
            SimpleNamespace(), req_sub, MessageChannel.Telegram, "tg-classic", "u1", "u",
            subscribe_oper_cls=sub_oper_cls, user_oper_cls=user_oper_cls,
        )
        assert sub_msgs[-1].parse_mode is None
        assert "点击名称可管理" not in sub_msgs[-1].text
        assert "<table" not in sub_msgs[-1].text

        # 3) /downloading 面板：Rich 开启无 blockquote，关闭切换经典模式
        dl_msgs = []
        monkeypatch.setattr("app.chain.download.update_or_post_message", lambda **kw: dl_msgs.append(SimpleNamespace(**kw)))
        dl_chain = DownloadChain.__new__(DownloadChain)
        dl_chain._download_page_size = 5
        dl_torrent = DownloaderTorrent(
            downloader="qb", hash="0123456789abcdef", title="示例种子", site_name="示例站点",
            size=1024**3, progress=50.0, state="downloading", dlspeed="1M", upspeed="100K", left_time="10m",
        )
        dl_chain._get_download_queue = lambda: [dl_torrent]
        download_interaction_manager.clear()
        req_dl = download_interaction_manager.create_or_replace("u1", "/downloading", MessageChannel.Telegram, "tg-rich", "u")
        req_dl.awaiting_input = f"confirm_delete:{dl_torrent.hash}"
        dl_chain._render_download_interaction(req_dl, MessageChannel.Telegram, "tg-rich", "u1", "u", notice="已操作")
        assert dl_msgs[-1].parse_mode == "HTML"
        assert "<blockquote>" not in dl_msgs[-1].text

        dl_chain._render_download_interaction(req_dl, MessageChannel.Telegram, "tg-classic", "u1", "u", notice="已操作")
        assert dl_msgs[-1].parse_mode is None
        assert "<table" not in dl_msgs[-1].text
        download_interaction_manager.clear()
