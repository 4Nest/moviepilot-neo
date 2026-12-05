from datetime import datetime, timedelta
from types import SimpleNamespace
from unittest.mock import patch

from app.chain import subscribe as subscribe_module
from app.chain.subscribe import SubscribeChain
from app.schemas.types import MediaType


class _SubscribeOper:
    """
    最小订阅 Oper 替身，隔离订阅搜索状态流转测试的数据库访问。
    """

    subscribe = None
    updates = []

    def get(self, sid: int):
        """
        按 ID 返回测试订阅对象。
        """
        return self.subscribe if self.subscribe and self.subscribe.id == sid else None

    def list(self, _state: str):
        """
        返回批量搜索需要的测试订阅列表。
        """
        return [self.subscribe] if self.subscribe else []

    def update(self, sid: int, payload: dict) -> None:
        """
        记录订阅状态更新请求。
        """
        self.updates.append((sid, payload))


def _new_subscribe(created_at: datetime) -> SimpleNamespace:
    """
    构造一个新建电影订阅。
    """
    return SimpleNamespace(
        id=31,
        name="测试电影",
        year="2026",
        type=MediaType.MOVIE.value,
        tmdbid=12345,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="12345",
        season=None,
        custom_words=None,
        date=created_at.strftime("%Y-%m-%d %H:%M:%S"),
        state="N",
        version_rules=None,
        episode_group=None,
    )


def test_new_subscribe_search_keeps_state_when_recently_created(monkeypatch) -> None:
    """
    新增 60 秒保护期内跳过搜索时，应保留 N 状态等待下一轮新增订阅搜索。
    """
    _SubscribeOper.subscribe = _new_subscribe(datetime.now())
    _SubscribeOper.updates = []
    monkeypatch.setattr(subscribe_module, "SubscribeOper", _SubscribeOper)

    with patch.object(SubscribeChain, "recognize_media", return_value=None) as recognize:
        chain = object.__new__(SubscribeChain)
        chain.search(state="N", manual=False)

    recognize.assert_not_called()
    assert _SubscribeOper.updates == []


def test_new_subscribe_search_keeps_state_when_recognize_fails(monkeypatch) -> None:
    """
    新增订阅识别失败被跳过时，并未真实执行搜索或缺失判断，应保持 N 状态等待后续重试。
    """
    _SubscribeOper.subscribe = _new_subscribe(datetime.now() - timedelta(minutes=2))
    _SubscribeOper.updates = []
    monkeypatch.setattr(subscribe_module, "SubscribeOper", _SubscribeOper)

    with patch.object(SubscribeChain, "recognize_media", return_value=None) as recognize:
        chain = object.__new__(SubscribeChain)
        chain.search(state="N", manual=False)

    recognize.assert_called_once()
    assert _SubscribeOper.updates == []


def test_new_subscribe_search_marks_state_after_attempt(monkeypatch) -> None:
    """
    新增订阅越过保护期并真实完成媒体识别与缺集判断/搜索后，应从 N 状态收敛为 R。
    """
    _SubscribeOper.subscribe = _new_subscribe(datetime.now() - timedelta(minutes=2))
    _SubscribeOper.subscribe.keyword = None
    _SubscribeOper.subscribe.best_version = 0
    _SubscribeOper.subscribe.filter_groups = []
    _SubscribeOper.subscribe.search_imdbid = 0
    _SubscribeOper.subscribe.sites = []
    _SubscribeOper.subscribe.include = None
    _SubscribeOper.subscribe.exclude = None
    _SubscribeOper.subscribe.quality = None
    _SubscribeOper.subscribe.resolution = None
    _SubscribeOper.subscribe.effect = None
    _SubscribeOper.updates = []
    monkeypatch.setattr(subscribe_module, "SubscribeOper", _SubscribeOper)
    monkeypatch.setattr(
        subscribe_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda *_args, **_kwargs: None),
    )
    monkeypatch.setattr(
        subscribe_module,
        "SearchChain",
        lambda: SimpleNamespace(process=lambda **_kwargs: []),
    )

    media = SimpleNamespace(
        type=MediaType.MOVIE,
        tmdb_id=12345,
        douban_id=None,
        bangumi_id=None,
        anilist_id=None,
        title="测试电影",
        title_year="测试电影 (2026)",
    )
    with patch.object(SubscribeChain, "recognize_media", return_value=media) as recognize, \
            patch.object(SubscribeChain, "check_and_handle_existing_media", return_value=(False, {})), \
            patch.object(SubscribeChain, "finish_subscribe_or_not"):
        chain = object.__new__(SubscribeChain)
        chain.search(state="N", manual=False)

    recognize.assert_called_once()
    assert any(sid == 31 and payload == {"state": "R"} for sid, payload in _SubscribeOper.updates)
