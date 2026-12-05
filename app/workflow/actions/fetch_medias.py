import posixpath
from typing import Iterable, List, Optional
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

from pydantic import Field

from app.workflow.actions import BaseAction
from app.chain.recommend import RecommendChain
from app.schemas import ActionParams, ActionContext
from app.core.config import settings, global_vars
from app.core.event import eventmanager
from app.log import logger
from app.schemas import RecommendSourceEventData, MediaInfo
from app.schemas.types import ChainEventType
from app.utils.http import RequestUtils


class FetchMediasParams(ActionParams):
    """
    获取媒体数据参数
    """
    source_type: Optional[str] = Field(default="ranking", description="来源")
    sources: Optional[List[str]] = Field(default=[], description="榜单")
    api_path: Optional[str] = Field(default=None, description="API路径")


class FetchMediasAction(BaseAction):
    """
    获取媒体数据
    """

    contract = {
        "outputs": [{"name": "medias", "label": "媒体", "kind": "list"}],
    }

    def __init__(self, action_id: str):
        super().__init__(action_id)

        self._medias = []
        self._has_error = False
        self.__inner_sources = [
            {
                "func": RecommendChain().tmdb_trending,
                "name": '流行趋势',
                "api_path": "recommend/tmdb_trending"
            },
            {
                "func": RecommendChain().douban_movie_showing,
                "name": '正在热映',
                "api_path": "recommend/douban_showing"
            },
            {
                "func": RecommendChain().bangumi_calendar,
                "name": 'Bangumi每日放送',
                "api_path": "recommend/bangumi_calendar"
            },
            {
                "func": RecommendChain().tmdb_movies,
                "name": 'TMDB热门电影',
                "api_path": "recommend/tmdb_movies"
            },
            {
                "func": RecommendChain().tmdb_tvs,
                "name": 'TMDB热门电视剧',
                "api_path": "recommend/tmdb_tvs?with_original_language=zh|en|ja|ko"
            },
            {
                "func": RecommendChain().douban_movie_hot,
                "name": '豆瓣热门电影',
                "api_path": "recommend/douban_movie_hot"
            },
            {
                "func": RecommendChain().douban_tv_hot,
                "name": '豆瓣热门电视剧',
                "api_path": "recommend/douban_tv_hot"
            },
            {
                "func": RecommendChain().douban_tv_animation,
                "name": '豆瓣热门动漫',
                "api_path": "recommend/douban_tv_animation"
            },
            {
                "func": RecommendChain().douban_movies,
                "name": '豆瓣最新电影',
                "api_path": "recommend/douban_movies"
            },
            {
                "func": RecommendChain().douban_tvs,
                "name": '豆瓣最新电视剧',
                "api_path": "recommend/douban_tvs"
            },
            {
                "func": RecommendChain().douban_movie_top250,
                "name": '豆瓣电影TOP250',
                "api_path": "recommend/douban_movie_top250"
            },
            {
                "func": RecommendChain().douban_tv_weekly_chinese,
                "name": '豆瓣国产剧集榜',
                "api_path": "recommend/douban_tv_weekly_chinese"
            },
            {
                "func": RecommendChain().douban_tv_weekly_global,
                "name": '豆瓣全球剧集榜',
                "api_path": "recommend/douban_tv_weekly_global"
            }
        ]

        # 广播事件，请示额外的推荐数据源支持
        self._registered_api_paths: frozenset[str] = frozenset()
        registered_paths: set[str] = set()
        event_data = RecommendSourceEventData()
        event = eventmanager.send_event(ChainEventType.RecommendSource, event_data)
        # 使用事件返回的上下文数据
        if event and event.event_data:
            event_data: RecommendSourceEventData = event.event_data
            if event_data.extra_sources:
                for extra_source in event_data.extra_sources:
                    source_dict = extra_source.model_dump()
                    self.__inner_sources.append(source_dict)
                    normalized_registered = self._normalize_registered_api_path(
                        source_dict.get("api_path")
                    )
                    if normalized_registered:
                        registered_paths.add(normalized_registered)
        self._registered_api_paths = frozenset(registered_paths)

    @classmethod
    @property
    def name(cls) -> str: # noqa
        return "获取媒体数据"

    @classmethod
    @property
    def description(cls) -> str: # noqa
        return "获取榜单等媒体数据列表"

    @classmethod
    @property
    def data(cls) -> dict: # noqa
        return FetchMediasParams().model_dump()

    @property
    def success(self) -> bool:
        return not self._has_error

    def __get_source(self, source: str):
        """
        获取数据源
        """
        for s in self.__inner_sources:
            if s['api_path'] == source:
                return s
        return None

    _ALLOWED_API_PREFIXES = ("/api/v1/recommend/", "/api/v1/discover/")

    @staticmethod
    def _normalize_internal_api_candidate(
        raw_api_path: Optional[str],
        *,
        prefix_v1: bool = False,
    ) -> tuple[str, str]:
        """
        校验内部 API 路径字符与结构合法性，返回 (规范化 path, 原始 query)。

        统一拦截空值、主机重定向（@ / // / scheme）、反斜杠、控制字符、fragment 与路径穿越（..）。
        """
        if not raw_api_path or not isinstance(raw_api_path, str):
            raise ValueError("媒体 API 路径不能为空")
        candidate = raw_api_path.strip()
        if (
            not candidate
            or "@" in candidate
            or "\\" in candidate
            or any(ord(ch) <= 32 or ord(ch) == 127 for ch in candidate)
            or candidate.startswith("//")
        ):
            raise ValueError(f"非法的媒体 API 路径：{raw_api_path}")

        if prefix_v1:
            if "://" in candidate:
                raise ValueError(f"非法的媒体数据源 API 路径：{raw_api_path}")
            if candidate.startswith("/"):
                if not candidate.startswith("/api/v1/"):
                    raise ValueError(f"非法的媒体数据源 API 路径：{raw_api_path}")
            else:
                candidate = f"/api/v1/{candidate}"

        parsed = urlsplit(candidate)
        if parsed.scheme or parsed.netloc or parsed.fragment:
            raise ValueError(f"非法的媒体 API 路径（不允许指定协议或主机）：{raw_api_path}")

        raw_path = parsed.path or ""
        if "//" in raw_path or ".." in raw_path.split("/"):
            raise ValueError(f"非法的媒体 API 路径（包含非法路径段）：{raw_api_path}")

        normalized_path = posixpath.normpath(raw_path)
        if raw_path.endswith("/") and not normalized_path.endswith("/"):
            normalized_path += "/"
        return normalized_path, parsed.query

    @classmethod
    def _normalize_registered_api_path(cls, raw_api_path: Optional[str]) -> Optional[str]:
        """
        将通过 ChainEventType.RecommendSource 注册的合法内部 api_path 归一化为标准 /api/v1/... 路径；
        拒绝任何路径穿越、协议/主机注入或越出 /api/v1/ 命名空间的注册项。
        """
        try:
            normalized_path, _ = cls._normalize_internal_api_candidate(
                raw_api_path, prefix_v1=True
            )
        except ValueError:
            return None
        trimmed = normalized_path.rstrip("/")
        if not trimmed.startswith("/api/v1/") or trimmed == "/api/v1":
            return None
        return trimmed

    @classmethod
    def _build_safe_internal_api_url(
        cls,
        raw_api_path: Optional[str],
        *,
        prefix_v1: bool = False,
        allowed_exact_paths: Optional[Iterable[str]] = None,
    ) -> str:
        """
        白名单校验内部推荐/发现 API 路径及已注册的 RecommendSource 路由，并使用 urllib.parse 安全拼接 token 参数，
        阻断主机重定向（@ / //）、路径穿越（..）、任意未注册内部接口与双问号 URL 损坏。
        """
        normalized_path, parsed_query = cls._normalize_internal_api_candidate(
            raw_api_path, prefix_v1=prefix_v1
        )
        normalized_exact = normalized_path.rstrip("/")
        registered_set = {
            path.rstrip("/")
            for path in (allowed_exact_paths or ())
            if isinstance(path, str) and path.startswith("/api/v1/")
        }
        if not normalized_path.startswith(cls._ALLOWED_API_PREFIXES) and normalized_exact not in registered_set:
            raise ValueError(
                f"媒体 API 路径仅允许 /api/v1/recommend/、/api/v1/discover/ 或已注册的推荐数据源：{raw_api_path}"
            )

        query_pairs = [
            (k, v) for k, v in parse_qsl(parsed_query, keep_blank_values=True)
            if k != "token"
        ]
        query_pairs.append(("token", settings.API_TOKEN))
        safe_query = urlencode(query_pairs)
        return urlunsplit(("http", f"127.0.0.1:{settings.PORT}", normalized_path, safe_query, ""))

    def execute(self, workflow_id: int, params: dict, context: ActionContext) -> ActionContext:
        """
        获取媒体数据，填充到medias
        """
        params = FetchMediasParams(**params)
        try:
            if params.source_type == "ranking":
                for api_path in params.sources:
                    if global_vars.is_workflow_stopped(workflow_id):
                        break
                    source = self.__get_source(api_path)
                    if not source:
                        continue
                    logger.info(f"获取媒体数据 {source} ...")
                    name = source.get("name")
                    results = []
                    if source.get("func"):
                        results = source['func']()
                    else:
                        # 白名单校验（含已注册 RecommendSource 路由）并安全构造内部 API URL
                        api_url = self._build_safe_internal_api_url(
                            source.get("api_path"),
                            prefix_v1=True,
                            allowed_exact_paths=self._registered_api_paths,
                        )
                        res = RequestUtils(timeout=15).post_res(api_url)
                        if res:
                            results = res.json()
                    if results:
                        logger.info(f"{name} 获取到 {len(results)} 条数据")
                        self._medias.extend([MediaInfo(**r) for r in results])
                    else:
                        logger.error(f"{name} 获取数据失败")
            else:
                # 白名单校验自定义 API 路径（含已注册 RecommendSource 路由）并安全拼接参数
                api_url = self._build_safe_internal_api_url(
                    params.api_path,
                    prefix_v1=False,
                    allowed_exact_paths=self._registered_api_paths,
                )
                res = RequestUtils(timeout=15).post_res(api_url)
                if res:
                    results = res.json()
                    if results:
                        logger.info(f"{params.api_path} 获取到 {len(results)} 条数据")
                        self._medias.extend([MediaInfo(**r) for r in results])
        except Exception as e:
            logger.error(f"获取媒体数据失败: {e}")
            self._has_error = True

        if self._medias:
            context.medias.extend(self._medias)

        self.job_done(f"获取到 {len(self._medias)} 条媒数据")
        return context
