import random
from typing import Optional, List

from app import schemas
from app.chain import ChainBase
from app.core.context import MediaInfo
from app.schemas import MediaType


class TmdbChain(ChainBase):
    """
    TheMovieDB处理链，单例运行
    """

    def tmdb_discover(self, mtype: MediaType,
                      sort_by: str,
                      with_genres: str,
                      with_original_language: str,
                      with_keywords: str,
                      with_watch_providers: str,
                      vote_average: float,
                      vote_count: int,
                      release_date: str,
                      page: Optional[int] = 1,
                      with_networks: Optional[str] = "",
                      release_date_lte: Optional[str] = "",
                      with_runtime_gte: Optional[int] = 0,
                      exclude_short_drama: Optional[bool] = False) -> Optional[List[MediaInfo]]:
        """
        :param mtype:  媒体类型
        :param sort_by:  排序方式
        :param with_genres:  类型
        :param with_original_language:  语言
        :param with_keywords:  关键字
        :param with_watch_providers:  提供商
        :param vote_average:  评分
        :param vote_count:  评分人数
        :param release_date:  上映日期下界
        :param page:  页码
        :param with_networks:  电视网络平台 ID
        :param release_date_lte:  上映日期上界
        :param with_runtime_gte:  最小时长（分钟）
        :param exclude_short_drama:  是否排除短剧
        :return: 媒体信息列表
        """
        extra_kwargs = {}
        if with_networks:
            extra_kwargs["with_networks"] = with_networks
        if release_date_lte:
            extra_kwargs["release_date_lte"] = release_date_lte
        if with_runtime_gte:
            extra_kwargs["with_runtime_gte"] = with_runtime_gte
        if exclude_short_drama:
            extra_kwargs["exclude_short_drama"] = exclude_short_drama
        return self.run_module("tmdb_discover", mtype=mtype,
                               sort_by=sort_by,
                               with_genres=with_genres,
                               with_original_language=with_original_language,
                               with_keywords=with_keywords,
                               with_watch_providers=with_watch_providers,
                               vote_average=vote_average,
                               vote_count=vote_count,
                               release_date=release_date,
                               page=page,
                               **extra_kwargs)

    def tmdb_trending(self, page: Optional[int] = 1) -> Optional[List[MediaInfo]]:
        """
        TMDB流行趋势
        :param page: 第几页
        :return: TMDB信息列表
        """
        return self.run_module("tmdb_trending", page=page)

    def tmdb_collection(self, collection_id: int) -> Optional[List[MediaInfo]]:
        """
        根据合集ID查询集合
        :param collection_id:  合集ID
        """
        return self.run_module("tmdb_collection", collection_id=collection_id)

    def tmdb_seasons(self, tmdbid: int) -> List[schemas.TmdbSeason]:
        """
        根据TMDBID查询themoviedb所有季信息
        :param tmdbid:  TMDBID
        """
        return self.run_module("tmdb_seasons", tmdbid=tmdbid)

    def tmdb_group_seasons(self, group_id: str) -> List[schemas.TmdbSeason]:
        """
        根据剧集组ID查询themoviedb所有季集信息
        :param group_id: 剧集组ID
        """
        return self.run_module("tmdb_group_seasons", group_id=group_id)

    def tmdb_episodes(self, tmdbid: int, season: int, episode_group: Optional[str] = None) -> List[schemas.TmdbEpisode]:
        """
        根据TMDBID查询某季的所有信信息
        :param tmdbid:  TMDBID
        :param season:  季
        :param episode_group:  剧集组
        """
        return self.run_module("tmdb_episodes", tmdbid=tmdbid, season=season, episode_group=episode_group)

    def movie_similar(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询类似电影
        :param tmdbid:  TMDBID
        """
        return self.run_module("tmdb_movie_similar", tmdbid=tmdbid)

    def tv_similar(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询类似电视剧
        :param tmdbid:  TMDBID
        """
        return self.run_module("tmdb_tv_similar", tmdbid=tmdbid)

    def movie_recommend(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询推荐电影
        :param tmdbid:  TMDBID
        """
        return self.run_module("tmdb_movie_recommend", tmdbid=tmdbid)

    def tv_recommend(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询推荐电视剧
        :param tmdbid:  TMDBID
        """
        return self.run_module("tmdb_tv_recommend", tmdbid=tmdbid)

    def movie_credits(self, tmdbid: int, page: Optional[int] = 1) -> Optional[List[schemas.MediaPerson]]:
        """
        根据TMDBID查询电影演职人员
        :param tmdbid:  TMDBID
        :param page:  页码
        """
        return self.run_module("tmdb_movie_credits", tmdbid=tmdbid, page=page)

    def tv_credits(self, tmdbid: int, page: Optional[int] = 1) -> Optional[List[schemas.MediaPerson]]:
        """
        根据TMDBID查询电视剧演职人员
        :param tmdbid:  TMDBID
        :param page:  页码
        """
        return self.run_module("tmdb_tv_credits", tmdbid=tmdbid, page=page)

    def person_detail(self, person_id: int) -> Optional[schemas.MediaPerson]:
        """
        根据TMDBID查询演职员详情
        :param person_id:  人物ID
        """
        return self.run_module("tmdb_person_detail", person_id=person_id)

    def person_credits(self, person_id: int, page: Optional[int] = 1) -> Optional[List[MediaInfo]]:
        """
        根据人物ID查询人物参演作品
        :param person_id:  人物ID
        :param page:  页码
        """
        return self.run_module("tmdb_person_credits", person_id=person_id, page=page)

    @staticmethod
    def _extract_backdrop_path(info) -> Optional[str]:
        """从 MediaInfo 对象或字典条目安全提取 backdrop_path。"""
        if isinstance(info, dict):
            return info.get("backdrop_path") or None
        return getattr(info, "backdrop_path", None) or None

    def get_random_wallpager(self) -> Optional[str]:
        """
        获取随机壁纸，缓存1个小时
        """
        infos = self.tmdb_trending()
        if infos:
            candidates = [
                path for info in infos
                if (path := self._extract_backdrop_path(info))
            ]
            if candidates:
                return random.choice(candidates)
        return None

    def get_trending_wallpapers(self, num: Optional[int] = 10) -> List[str]:
        """
        获取所有流行壁纸
        """
        infos = self.tmdb_trending()
        if infos:
            return [
                path for info in infos
                if (path := self._extract_backdrop_path(info))
            ][:num]
        return []

    async def async_tmdb_discover(self, mtype: MediaType,
                                  sort_by: str,
                                  with_genres: str,
                                  with_original_language: str,
                                  with_keywords: str,
                                  with_watch_providers: str,
                                  vote_average: float,
                                  vote_count: int,
                                  release_date: str,
                                  page: Optional[int] = 1,
                                  with_networks: Optional[str] = "",
                                  release_date_lte: Optional[str] = "",
                                  with_runtime_gte: Optional[int] = 0,
                                  exclude_short_drama: Optional[bool] = False) -> Optional[List[MediaInfo]]:
        """
        发现TMDB电影、剧集（异步版本）
        :param mtype:  媒体类型
        :param sort_by:  排序方式
        :param with_genres:  类型
        :param with_original_language:  语言
        :param with_keywords:  关键字
        :param with_watch_providers:  提供商
        :param vote_average:  评分
        :param vote_count:  评分人数
        :param release_date:  上映日期下界
        :param page:  页码
        :param with_networks:  电视网络平台 ID
        :param release_date_lte:  上映日期上界
        :param with_runtime_gte:  最小时长（分钟）
        :param exclude_short_drama:  是否排除短剧
        :return: 媒体信息列表
        """
        extra_kwargs = {}
        if with_networks:
            extra_kwargs["with_networks"] = with_networks
        if release_date_lte:
            extra_kwargs["release_date_lte"] = release_date_lte
        if with_runtime_gte:
            extra_kwargs["with_runtime_gte"] = with_runtime_gte
        if exclude_short_drama:
            extra_kwargs["exclude_short_drama"] = exclude_short_drama
        return await self.async_run_module("async_tmdb_discover", mtype=mtype,
                                           sort_by=sort_by,
                                           with_genres=with_genres,
                                           with_original_language=with_original_language,
                                           with_keywords=with_keywords,
                                           with_watch_providers=with_watch_providers,
                                           vote_average=vote_average,
                                           vote_count=vote_count,
                                           release_date=release_date,
                                           page=page,
                                           **extra_kwargs)

    async def async_tmdb_trending(self, page: Optional[int] = 1) -> Optional[List[MediaInfo]]:
        """
        TMDB流行趋势（异步版本）
        :param page: 第几页
        :return: TMDB信息列表
        """
        return await self.async_run_module("async_tmdb_trending", page=page)

    async def async_tmdb_collection(self, collection_id: int) -> Optional[List[MediaInfo]]:
        """
        根据合集ID查询集合（异步版本）
        :param collection_id:  合集ID
        """
        return await self.async_run_module("async_tmdb_collection", collection_id=collection_id)

    async def async_tmdb_seasons(self, tmdbid: int) -> List[schemas.TmdbSeason]:
        """
        根据TMDBID查询themoviedb所有季信息（异步版本）
        :param tmdbid:  TMDBID
        """
        return await self.async_run_module("async_tmdb_seasons", tmdbid=tmdbid)

    async def async_tmdb_group_seasons(self, group_id: str) -> List[schemas.TmdbSeason]:
        """
        根据剧集组ID查询themoviedb所有季集信息（异步版本）
        :param group_id: 剧集组ID
        """
        return await self.async_run_module("async_tmdb_group_seasons", group_id=group_id)

    async def async_tmdb_episodes(self, tmdbid: int, season: int,
                                  episode_group: Optional[str] = None) -> List[schemas.TmdbEpisode]:
        """
        根据TMDBID查询某季的所有信信息（异步版本）
        :param tmdbid:  TMDBID
        :param season:  季
        :param episode_group:  剧集组
        """
        return await self.async_run_module("async_tmdb_episodes", tmdbid=tmdbid, season=season,
                                           episode_group=episode_group)

    async def async_movie_similar(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询类似电影（异步版本）
        :param tmdbid:  TMDBID
        """
        return await self.async_run_module("async_tmdb_movie_similar", tmdbid=tmdbid)

    async def async_tv_similar(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询类似电视剧（异步版本）
        :param tmdbid:  TMDBID
        """
        return await self.async_run_module("async_tmdb_tv_similar", tmdbid=tmdbid)

    async def async_movie_recommend(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询推荐电影（异步版本）
        :param tmdbid:  TMDBID
        """
        return await self.async_run_module("async_tmdb_movie_recommend", tmdbid=tmdbid)

    async def async_tv_recommend(self, tmdbid: int) -> Optional[List[MediaInfo]]:
        """
        根据TMDBID查询推荐电视剧（异步版本）
        :param tmdbid:  TMDBID
        """
        return await self.async_run_module("async_tmdb_tv_recommend", tmdbid=tmdbid)

    async def async_movie_credits(self, tmdbid: int, page: Optional[int] = 1) -> Optional[List[schemas.MediaPerson]]:
        """
        根据TMDBID查询电影演职人员（异步版本）
        :param tmdbid:  TMDBID
        :param page:  页码
        """
        return await self.async_run_module("async_tmdb_movie_credits", tmdbid=tmdbid, page=page)

    async def async_tv_credits(self, tmdbid: int, page: Optional[int] = 1) -> Optional[List[schemas.MediaPerson]]:
        """
        根据TMDBID查询电视剧演职人员（异步版本）
        :param tmdbid:  TMDBID
        :param page:  页码
        """
        return await self.async_run_module("async_tmdb_tv_credits", tmdbid=tmdbid, page=page)

    async def async_person_detail(self, person_id: int) -> Optional[schemas.MediaPerson]:
        """
        根据TMDBID查询演职员详情（异步版本）
        :param person_id:  人物ID
        """
        return await self.async_run_module("async_tmdb_person_detail", person_id=person_id)

    async def async_person_credits(self, person_id: int, page: Optional[int] = 1) -> Optional[List[MediaInfo]]:
        """
        根据人物ID查询人物参演作品（异步版本）
        :param person_id:  人物ID
        :param page:  页码
        """
        return await self.async_run_module("async_tmdb_person_credits", person_id=person_id, page=page)

    async def async_get_random_wallpager(self) -> Optional[str]:
        """
        获取随机壁纸（异步版本），缓存1个小时
        """
        infos = await self.async_tmdb_trending()
        if infos:
            candidates = [
                path for info in infos
                if (path := self._extract_backdrop_path(info))
            ]
            if candidates:
                return random.choice(candidates)
        return None

    async def async_get_trending_wallpapers(self, num: Optional[int] = 10) -> List[str]:
        """
        获取所有流行壁纸（异步版本）
        """
        infos = await self.async_tmdb_trending()
        if infos:
            return [
                path for info in infos
                if (path := self._extract_backdrop_path(info))
            ][:num]
        return []
