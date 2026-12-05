import inspect
from typing import Optional

from pydantic import Field, field_validator

from app.workflow.actions import BaseAction
from app.chain.download import DownloadChain
from app.chain.media import MediaChain
from app.core.config import global_vars
from app.core.metainfo import MetaInfo
from app.helper.directory import validate_download_save_path
from app.log import logger
from app.schemas import ActionParams, ActionContext, DownloadTask, ExistMediaInfo, MediaType


class AddDownloadParams(ActionParams):
    """
    添加下载资源参数
    """
    downloader: Optional[str] = Field(default=None, description="下载器")
    save_path: Optional[str] = Field(default=None, description="保存路径, 支持<storage>:<path>, 如rclone:/MP, smb:/server/share/Movies等")
    labels: Optional[str] = Field(default=None, description="标签（,分隔）")
    only_lack: Optional[bool] = Field(default=False, description="仅下载缺失的资源")
    max_downloads: Optional[int] = Field(
        default=None,
        description="单次运行最多添加下载任务数（留空或 <=0 表示不限制）",
    )

    @field_validator("max_downloads", mode="before")
    @classmethod
    def normalize_max_downloads(cls, value):
        """将空字符串或非正整数规范化为 None（不限制单次下载数）。"""
        if value is None or (isinstance(value, str) and not value.strip()):
            return None
        parsed = int(value)
        return parsed if parsed > 0 else None

    @field_validator("save_path", mode="before")
    @classmethod
    def normalize_save_path(cls, value: Optional[str]) -> Optional[str]:
        """工作流表单留空表示自动选择目录，不作为显式空路径传给下载链。"""
        if isinstance(value, str) and not value.strip():
            return None
        return value


class AddDownloadAction(BaseAction):
    """
    添加下载资源
    """

    contract = {
        "inputs": [{"name": "torrents", "label": "资源", "kind": "list"}],
        "outputs": [{"name": "downloads", "label": "下载任务", "kind": "list"}],
        "concurrency_key": "download",
    }

    def __init__(self, action_id: str):
        super().__init__(action_id)
        self._added_downloads = []
        self._has_error = False

    @classmethod
    @property
    def name(cls) -> str:  # noqa
        return "添加下载"

    @classmethod
    @property
    def description(cls) -> str:  # noqa
        return "根据资源列表添加下载任务"

    @classmethod
    @property
    def data(cls) -> dict:  # noqa
        return AddDownloadParams().model_dump()

    @property
    def success(self) -> bool:
        return not self._has_error

    @staticmethod
    def _supports_return_detail(download_single_fn) -> bool:
        """判断 download_single 可调用对象是否支持 return_detail 参数。"""
        try:
            signature = inspect.signature(download_single_fn)
        except (TypeError, ValueError):
            return False
        for param in signature.parameters.values():
            if param.kind == inspect.Parameter.VAR_KEYWORD or param.name == "return_detail":
                return True
        return False

    def execute(self, workflow_id: int, params: dict, context: ActionContext) -> ActionContext:
        """
        将上下文中的torrents添加到下载任务中
        """
        params = AddDownloadParams(**params)
        _started = False
        _capped_skipped = 0
        skip_counts = {
            "cached": 0,
            "exists": 0,
            "multi_season": 0,
            "unrecognized": 0,
            "query_failed": 0,
            "download_failed": 0,
        }

        # 显式配置了保存路径时在批次前统一预校验，避免每个候选重复撞墙刷屏。
        if params.save_path is not None:
            try:
                params.save_path = validate_download_save_path(params.save_path)
            except ValueError as err:
                self._has_error = True
                logger.warning(
                    f"添加下载保存路径配置非法（{params.save_path}）：{err}，"
                    f"提前中止本轮 {len(context.torrents)} 个候选下载"
                )
                self.job_done(f"保存路径配置非法：{err}，已跳过本轮 {len(context.torrents)} 个候选资源")
                return context

        aborted_by_save_path = False
        save_path_error = ""
        for idx, t in enumerate(context.torrents):
            if global_vars.is_workflow_stopped(workflow_id):
                break
            if params.max_downloads and len(self._added_downloads) >= params.max_downloads:
                _capped_skipped = len(context.torrents) - idx
                logger.info(
                    f"已达到单次最大下载数量限制 ({params.max_downloads})，本次跳过其余 {_capped_skipped} 个候选资源"
                )
                break
            # 检查缓存
            cache_key = f"{t.torrent_info.site}-{t.torrent_info.title}"
            if self.check_cache(workflow_id, cache_key):
                logger.debug(f"{t.torrent_info.title} 已添加过下载，跳过")
                skip_counts["cached"] += 1
                continue
            if not t.meta_info:
                t.meta_info = MetaInfo(title=t.torrent_info.title, subtitle=t.torrent_info.description)
            if not t.media_info:
                t.media_info = MediaChain().recognize_by_meta(
                    t.meta_info,
                    obtain_images=False,
                )
            if not t.media_info:
                self._has_error = True
                skip_counts["unrecognized"] += 1
                logger.warning(f"{t.torrent_info.title} 未识别到媒体信息，无法下载")
                continue
            if params.only_lack:
                exists_info = DownloadChain().media_exists(t.media_info)
                if isinstance(exists_info, ExistMediaInfo) and exists_info.query_failed:
                    self._has_error = True
                    skip_counts["query_failed"] += 1
                    logger.warning(f"{t.torrent_info.title} 媒体库查询失败，无法确认缺失，跳过本次下载")
                    continue
                if exists_info:
                    if t.media_info.type == MediaType.MOVIE:
                        # 电影
                        logger.debug(f"{t.torrent_info.title} 媒体库中已存在，跳过")
                        skip_counts["exists"] += 1
                        continue
                    else:
                        # 电视剧
                        exists_seasons = exists_info.seasons or {}
                        season_list = getattr(t.meta_info, "season_list", None) or []
                        if len(season_list) > 1:
                            # 多季不下载
                            logger.debug(f"{t.meta_info.title} 有多季，跳过")
                            skip_counts["multi_season"] += 1
                            continue
                        season = (
                            season_list[0]
                            if season_list
                            else (t.meta_info.begin_season if t.meta_info.begin_season is not None else 1)
                        )
                        exists_episodes = exists_seasons.get(season)
                        if exists_episodes:
                            torrent_episodes = getattr(t.meta_info, "episode_list", None) or []
                            if torrent_episodes:
                                if set(torrent_episodes).issubset(exists_episodes):
                                    logger.debug(
                                        f"{t.meta_info.title} 第 {season} 季第 {torrent_episodes} 集已存在，跳过"
                                    )
                                    skip_counts["exists"] += 1
                                    continue
                            else:
                                # 整季包（episode_list 为空）只有在媒体库已覆盖本季全部已知集数时才跳过。
                                media_seasons = getattr(t.media_info, "seasons", None) or {}
                                season_total_episodes = media_seasons.get(season) or []
                                if season_total_episodes and set(season_total_episodes).issubset(exists_episodes):
                                    logger.debug(f"{t.meta_info.title} 第 {season} 季全季已存在，跳过")
                                    skip_counts["exists"] += 1
                                    continue

            _started = True
            download_chain = DownloadChain()
            download_error = ""
            if self._supports_return_detail(download_chain.download_single):
                result = download_chain.download_single(
                    context=t,
                    downloader=params.downloader,
                    save_path=params.save_path,
                    label=params.labels,
                    return_detail=True,
                )
                if isinstance(result, tuple) and len(result) == 2:
                    did, download_error = result
                else:
                    did = result
            else:
                did = download_chain.download_single(
                    context=t,
                    downloader=params.downloader,
                    save_path=params.save_path,
                    label=params.labels,
                )
            if did:
                self._added_downloads.append(did)
                # 保存缓存
                self.save_cache(workflow_id, cache_key)
            else:
                skip_counts["download_failed"] += 1
                if download_error and "保存路径" in str(download_error):
                    aborted_by_save_path = True
                    save_path_error = str(download_error)
                    self._has_error = True
                    remaining = len(context.torrents) - idx - 1
                    logger.warning(
                        f"添加下载因保存路径配置非法失败（{save_path_error}），"
                        f"提前中止本轮剩余 {remaining} 个候选资源"
                    )
                    break

        if context.torrents:
            summary_parts = [f"成功添加 {len(self._added_downloads)} 个"]
            if skip_counts["cached"]:
                summary_parts.append(f"缓存跳过 {skip_counts['cached']} 个")
            if skip_counts["exists"]:
                summary_parts.append(f"已存在跳过 {skip_counts['exists']} 个")
            if skip_counts["multi_season"]:
                summary_parts.append(f"多季跳过 {skip_counts['multi_season']} 个")
            if skip_counts["unrecognized"]:
                summary_parts.append(f"未识别跳过 {skip_counts['unrecognized']} 个")
            if skip_counts["query_failed"]:
                summary_parts.append(f"媒体库查询失败跳过 {skip_counts['query_failed']} 个")
            if skip_counts["download_failed"]:
                summary_parts.append(f"下载失败 {skip_counts['download_failed']} 个")
            if _capped_skipped:
                summary_parts.append(f"单次上限跳过 {_capped_skipped} 个")
            logger.info(
                f"添加下载批次汇总（共 {len(context.torrents)} 个候选）：" + "，".join(summary_parts)
            )

        if self._added_downloads:
            context.downloads.extend(
                [DownloadTask(download_id=did, downloader=params.downloader) for did in self._added_downloads]
            )
        elif _started:
            self._has_error = True

        if aborted_by_save_path:
            self.job_done(f"保存路径配置非法：{save_path_error}，已提前中止本轮添加下载")
        elif _capped_skipped > 0:
            self.job_done(
                f"已添加 {len(self._added_downloads)} 个下载任务（触发单次上限 {params.max_downloads}，跳过剩余 {_capped_skipped} 个）"
            )
        else:
            self.job_done(f"已添加 {len(self._added_downloads)} 个下载任务")
        return context
