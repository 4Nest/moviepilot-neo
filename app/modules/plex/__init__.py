from __future__ import annotations

from typing import Optional, Tuple, Union, Any, List, Generator, Dict, TYPE_CHECKING

from app import schemas
from app.core.context import MediaInfo
from app.log import logger
from app.modules import _ModuleBase, _MediaServerBase
from app.schemas.types import MediaType, ModuleType, MediaServerType

if TYPE_CHECKING:
    from app.modules.plex.plex import Plex


def __getattr__(name: str) -> Any:
    """按需导出 Plex 客户端，兼容插件的旧导入路径并保留延迟加载。"""
    if name == "Plex":
        from app.modules.plex.plex import Plex
        return Plex
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


class PlexModule(_ModuleBase, _MediaServerBase["Plex"]):

    def init_module(self) -> None:
        """
        初始化模块
        """
        super().init_service(service_name="plex", service_type=self._create_client)

    @staticmethod
    def _create_client(conf) -> Plex:
        """
        按配置创建 Plex 客户端。
        plexapi 导入约占 3.5MB 常驻内存，未配置 Plex 时不会走到这里，因此在此按需导入。
        """
        from app.modules.plex.plex import Plex
        return Plex(**conf.config, sync_libraries=conf.sync_libraries)

    @staticmethod
    def get_name() -> str:
        return "Plex"

    @staticmethod
    def get_type() -> ModuleType:
        """
        获取模块类型
        """
        return ModuleType.MediaServer

    @staticmethod
    def get_subtype() -> MediaServerType:
        """
        获取模块子类型
        """
        return MediaServerType.Plex

    @staticmethod
    def get_priority() -> int:
        """
        获取模块优先级，数字越小优先级越高，只有同一接口下优先级才生效
        """
        return 3

    def stop(self) -> None:
        """停止模块"""
        for server in self.get_instances().values():
            try:
                if server:
                    server.close()
            except Exception as err:
                logger.error(f"停止Plex模块实例失败：{err}")

    def test(self) -> Optional[Tuple[bool, str]]:
        """
        测试模块连接性
        """
        if not self.get_instances():
            return None
        for name, server in self.get_instances().items():
            if server.is_inactive():
                server.reconnect()
            if not server.get_librarys():
                return False, f"无法连接Plex服务器：{name}"
        return True, ""

    def init_setting(self) -> Tuple[str, Union[str, bool]]:
        pass

    def scheduler_job(self) -> None:
        """
        定时任务，每10分钟调用一次
        """
        # 定时重连
        for name, server in self.get_instances().items():
            if server.is_inactive():
                logger.info(f"Plex {name} 服务器连接断开，尝试重连 ...")
                server.reconnect()

    def webhook_parser(self, body: Any, form: Any, args: Any) -> Optional[schemas.WebhookEventInfo]:
        """
        解析Webhook报文体
        :param body:  请求体
        :param form:  请求表单
        :param args:  请求参数
        :return: 字典，解析为消息时需要包含：title、text、image
        """
        source = args.get("source")
        if source:
            server: Plex = self.get_instance(source)
            if not server:
                return None
            result = server.get_webhook_message(form)
            if result:
                result.server_name = source
            return result

        for server in self.get_instances().values():
            if server:
                result = server.get_webhook_message(form)
                if result:
                    return result
        return None

    @staticmethod
    def _is_matching_movie_item(movie: schemas.MediaServerItem, mediainfo: MediaInfo) -> bool:
        """校验按 itemid 查回的电影条目类型与 TMDB ID 是否与目标电影一致。"""
        raw_type = str(movie.item_type or "").strip().lower()
        if raw_type and raw_type not in {"movie", "电影", "video"}:
            return False
        if mediainfo.tmdb_id and movie.tmdbid and str(mediainfo.tmdb_id) != str(movie.tmdbid):
            return False
        return True

    def media_exists(self, mediainfo: MediaInfo, itemid: Optional[str] = None,
                     server: Optional[str] = None,
                     *,
                     raise_on_query_failure: bool = False) -> Optional[schemas.ExistMediaInfo]:
        """
        判断媒体文件是否存在
        :param mediainfo:  识别的媒体信息
        :param itemid:  媒体服务器ItemID
        :param server:  媒体服务器名称
        :param raise_on_query_failure: 查询失败时抛 MediaServerQueryError 而不是返回 query_failed 标记
        :return: 如不存在返回 None；查询失败返回带 query_failed 标记的信息；存在时返回已有季集或电影信息
        :raises MediaServerQueryError: 查询失败且 raise_on_query_failure 为 True 时
        """
        if server:
            servers = [(server, self.get_instance(server))]
        else:
            servers = self.get_instances().items()
        query_failure = None
        failed_servers: List[str] = []
        combined_result: Optional[schemas.ExistMediaInfo] = None
        combined_seasons: Dict[int, set] = {}
        for name, s in servers:
            if not s:
                continue
            if mediainfo.type == MediaType.MOVIE:
                if itemid:
                    movie = s.get_iteminfo(itemid)
                    if movie and self._is_matching_movie_item(movie, mediainfo):
                        logger.debug(f"媒体库 {name} 中找到了 {movie}")
                        return schemas.ExistMediaInfo(
                            type=MediaType.MOVIE,
                            server_type="plex",
                            server=name,
                            itemid=movie.item_id
                        )
                movies = s.get_movies(title=mediainfo.title,
                                      original_title=mediainfo.original_title,
                                      year=mediainfo.year,
                                      tmdb_id=mediainfo.tmdb_id)
                if movies is None:
                    logger.warning(f"{mediainfo.title_year} 在媒体库 {name} 中的电影查询失败")
                    failed_servers.append(str(name))
                    query_failure = schemas.ExistMediaInfo(
                        type=MediaType.MOVIE,
                        server_type="plex",
                        server=name,
                        query_failed=True,
                    )
                    continue
                if not movies:
                    logger.debug(f"{mediainfo.title_year} 没有在媒体库 {name} 中")
                    continue
                logger.debug(f"媒体库 {name} 中找到了 {movies}")
                return schemas.ExistMediaInfo(
                    type=MediaType.MOVIE,
                    server_type="plex",
                    server=name,
                    itemid=movies[0].item_id
                )
            else:
                resolved_itemid, tvs = s.get_tv_episodes(title=mediainfo.title,
                                                         original_title=mediainfo.original_title,
                                                         year=mediainfo.year,
                                                         tmdb_id=mediainfo.tmdb_id,
                                                         item_id=itemid)
                if tvs is None:
                    logger.warning(f"{mediainfo.title_year} 在媒体库 {name} 中的季集查询失败")
                    failed_servers.append(str(name))
                    query_failure = schemas.ExistMediaInfo(
                        type=MediaType.TV,
                        server_type="plex",
                        server=name,
                        query_failed=True,
                    )
                    continue
                if not tvs:
                    logger.debug(f"{mediainfo.title_year} 没有在媒体库 {name} 中")
                    continue
                logger.debug(f"{mediainfo.title_year} 在媒体库 {name} 中找到了这些季集：{tvs}")
                found = schemas.ExistMediaInfo(
                    type=MediaType.TV,
                    seasons=tvs,
                    server_type="plex",
                    server=name,
                    itemid=resolved_itemid,
                    query_failed=query_failure is not None,
                )
                if not raise_on_query_failure:
                    return found
                combined_result = combined_result or found
                for season_index, episodes in tvs.items():
                    combined_seasons.setdefault(season_index, set()).update(episodes)
        if failed_servers and raise_on_query_failure:
            raise schemas.MediaServerQueryError(
                f"媒体库查询失败，未能确认 {mediainfo.title_year} 是否已入库：{', '.join(failed_servers)}"
            )
        if combined_result is not None:
            return combined_result.model_copy(update={
                "seasons": {season_index: sorted(episodes) for season_index, episodes in combined_seasons.items()},
                "query_failed": False,
            })
        return query_failure

    def media_statistic(self, server: Optional[str] = None) -> Optional[List[schemas.Statistic]]:
        """
        媒体数量统计
        """
        if server:
            server_obj: Plex = self.get_instance(server)
            if not server_obj:
                return None
            servers = [server_obj]
        else:
            servers = self.get_instances().values()
        media_statistics = []
        for s in servers:
            media_statistic = s.get_medias_count()
            if not media_statistic:
                continue
            media_statistic.user_count = 1
            media_statistics.append(media_statistic)
        return media_statistics

    def mediaserver_librarys(self, server: Optional[str] = None, hidden: Optional[bool] = False,
                             **kwargs) -> Optional[List[schemas.MediaServerLibrary]]:
        """
        媒体库列表
        """
        server_obj: Plex = self.get_instance(server)
        if server_obj:
            return server_obj.get_librarys(hidden)
        return None

    def mediaserver_items(self, server: str, library_id: Union[str, int], start_index: Optional[int] = 0,
                          limit: Optional[int] = -1) -> Optional[Generator]:
        """
        获取媒体服务器项目列表，支持分页和不分页逻辑，默认不分页获取所有数据

        :param server: 媒体服务器名称
        :param library_id: 媒体库ID，用于标识要获取的媒体库
        :param start_index: 起始索引，用于分页获取数据。默认为 0，即从第一个项目开始获取
        :param limit: 每次请求的最大项目数，用于分页。如果为 None 或 -1，则表示一次性获取所有数据，默认为 -1

        :return: 返回一个生成器对象，用于逐步获取媒体服务器中的项目
        """
        server_obj: Plex = self.get_instance(server)
        if server_obj:
            return server_obj.get_items(library_id, start_index, limit)
        return None

    def mediaserver_items_count(self, server: str, library_id: Union[str, int]) -> Optional[int]:
        """
        获取指定媒体库可同步的媒体条目总数

        :param server: 媒体服务器名称
        :param library_id: 媒体库ID
        :return: 媒体条目总数，查询失败时返回None
        """
        server_obj: Plex = self.get_instance(server)
        if server_obj:
            return server_obj.get_items_count(library_id)
        return None

    def mediaserver_iteminfo(self, server: str, item_id: str) -> Optional[schemas.MediaServerItem]:
        """
        媒体库项目详情
        """
        server_obj: Plex = self.get_instance(server)
        if server_obj:
            return server_obj.get_iteminfo(item_id)
        return None

    def mediaserver_tv_episodes(self, server: str,
                                item_id: Union[str, int]) -> Optional[List[schemas.MediaServerSeasonInfo]]:
        """
        获取剧集信息
        """
        server_obj: Plex = self.get_instance(server)
        if not server_obj:
            return None
        _, seasoninfo = server_obj.get_tv_episodes(item_id=item_id)
        if seasoninfo is None:
            return None
        if not seasoninfo:
            return []
        return [schemas.MediaServerSeasonInfo(
            season=season,
            episodes=episodes
        ) for season, episodes in seasoninfo.items()]

    def mediaserver_playing(self, server: str, count: Optional[int] = 20,
                            **kwargs) -> Optional[List[schemas.MediaServerPlayItem]]:
        """
        获取媒体服务器正在播放信息
        """
        server_obj: Plex = self.get_instance(server)
        if not server_obj:
            return None
        return server_obj.get_resume(num=count)

    def mediaserver_latest(self, server: Optional[str] = None, count: Optional[int] = 20,
                           **kwargs) -> Optional[List[schemas.MediaServerPlayItem]]:
        """
        获取媒体服务器最新入库条目
        """
        server_obj: Plex = self.get_instance(server)
        if not server_obj:
            return None
        return server_obj.get_latest(num=count)

    def mediaserver_latest_images(self,
                                  server: Optional[str] = None,
                                  count: Optional[int] = 20,
                                  username: Optional[str] = None,
                                  **kwargs
                                  ) -> List[str]:
        """
        获取媒体服务器最新入库条目的图片

        :param server: 媒体服务器名称
        :param count: 获取数量
        :param username: 用户名
        :return: 图片链接列表
        """
        server_obj: Plex = self.get_instance(server)
        if not server_obj:
            return []

        links = []
        items = self.mediaserver_latest(server=server, count=count, username=username) or []
        for item in items:
            link = server_obj.get_remote_image_by_id(item_id=item.id,
                                                     image_type="Backdrop",
                                                     plex_url=False)
            if link:
                links.append(link)
        return links

    def mediaserver_play_url(self, server: str, item_id: Union[str, int]) -> Optional[str]:
        """
        获取媒体库播放地址
        """
        server_obj: Plex = self.get_instance(server)
        if not server_obj:
            return None
        return server_obj.get_play_url(item_id)

    def mediaserver_season_episode_ids(self, server: str, item_id: Union[str, int],
                                       season: int) -> Optional[Dict[int, str]]:
        """
        获取指定季的集号到条目 ID 映射

        :param server: Plex 媒体服务器名称
        :param item_id: 剧集在 Plex 中的条目 ID / key
        :param season: 季号
        :return: 集号到条目 ID 的映射，服务器不可用或无数据时返回 None
        """
        server_obj: Plex = self.get_instance(server)
        if not server_obj:
            return None
        return server_obj.get_season_episode_ids(str(item_id), season)

    def mediaserver_image_headers(
        self,
        server: Optional[str] = None,
        image_url: Optional[str] = None,
        **kwargs,
    ) -> Optional[Dict[str, str]]:
        """
        获取 Plex 媒体服务器同源图片请求的服务端鉴权头。
        """
        if not image_url:
            return None
        if server:
            server_obj: Optional[Plex] = self.get_instance(server)
            if not server_obj:
                return None
            return server_obj.get_image_headers(image_url)
        for server_obj in self.get_instances().values():
            if server_obj and (headers := server_obj.get_image_headers(image_url)):
                return headers
        return None
