from typing import List, Optional

from pydantic import ValidationError

from app import schemas
from app.db.systemconfig_oper import SystemConfigOper
from app.log import logger
from app.schemas.types import SystemConfigKey


class StorageHelper:
    """
    存储帮助类
    """

    @staticmethod
    def get_storagies() -> List[schemas.StorageConf]:
        """
        获取所有存储设置
        """
        storage_confs = SystemConfigOper().get(SystemConfigKey.Storages)
        if not storage_confs:
            return []
        if not isinstance(storage_confs, list):
            logger.warning(f"Storages 配置格式无效（{type(storage_confs).__name__}），已忽略")
            return []
        allowed_fields = set(schemas.StorageConf.model_fields.keys())
        result: List[schemas.StorageConf] = []
        for conf in storage_confs:
            if not isinstance(conf, dict):
                logger.warning(f"Storages 配置项格式不正确，已跳过：{conf!r}")
                continue
            try:
                result.append(schemas.StorageConf(**conf))
            except ValidationError as err:
                extra_keys = sorted(set(conf.keys()) - allowed_fields)
                if extra_keys:
                    filtered = {k: v for k, v in conf.items() if k in allowed_fields}
                    try:
                        result.append(schemas.StorageConf(**filtered))
                        logger.warning(
                            f"Storages 配置 {conf.get('name') or conf.get('type')!r} "
                            f"包含未识别字段 {', '.join(extra_keys)}，已忽略多余字段加载"
                        )
                        continue
                    except ValidationError as retry_err:
                        err = retry_err
                logger.error(
                    f"Storages 配置 {conf.get('name') or conf.get('type')!r} "
                    f"校验失败，已跳过：{err}"
                )
        return result

    def get_storage(self, storage: str) -> Optional[schemas.StorageConf]:
        """
        获取指定存储配置
        """
        storagies = self.get_storagies()
        for s in storagies:
            if s.type == storage:
                return s
        return None

    def set_storage(self, storage: str, conf: dict):
        """
        设置存储配置
        """
        storagies = self.get_storagies()
        if not storagies:
            storagies = [
                schemas.StorageConf(
                    type=storage,
                    config=conf
                )
            ]
        else:
            for s in storagies:
                if s.type == storage:
                    s.config = conf
                    break
        SystemConfigOper().set(SystemConfigKey.Storages, [s.model_dump() for s in storagies])

    def add_storage(self, storage: str, name: str, conf: dict):
        """
        添加存储配置
        """
        storagies = self.get_storagies()
        if not storagies:
            storagies = [
                schemas.StorageConf(
                    type=storage,
                    name=name,
                    config=conf
                )
            ]
        else:
            storagies.append(schemas.StorageConf(
                type=storage,
                name=name,
                config=conf
            ))
        SystemConfigOper().set(SystemConfigKey.Storages, [s.model_dump() for s in storagies])

    def reset_storage(self, storage: str):
        """
        重置存储配置
        """
        storagies = self.get_storagies()
        for s in storagies:
            if s.type == storage:
                s.config = {}
                break
        SystemConfigOper().set(SystemConfigKey.Storages, [s.model_dump() for s in storagies])
