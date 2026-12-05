import os
import shutil
import threading
from io import StringIO
from pathlib import Path
from typing import Union

import ruamel.yaml
from ruamel.yaml import CommentedMap

from app.core.config import settings
from app.log import logger
from app.schemas.category import CategoryConfig
from app.utils.singleton import WeakSingleton

HEADER_COMMENTS = """####### 配置说明 #######
# 1. 该配置文件用于配置电影和电视剧的分类策略，配置后程序会按照配置的分类策略名称进行分类，配置文件采用yaml格式，需要严格符合语法规则
# 2. 配置文件中的一级分类名称：`movie`、`tv` 为固定名称不可修改，二级名称同时也是目录名称，会按先后顺序匹配，匹配后程序会按这个名称建立二级目录
# 3. 支持的分类条件：
#   `original_language` 语种，具体含义参考下方字典
#   `production_countries` 国家或地区（电影）、`origin_country` 国家或地区（电视剧），具体含义参考下方字典
#   `genre_ids` 内容类型，具体含义参考下方字典
#   `release_year` 发行年份，格式：YYYY，电影实际对应`release_date`字段，电视剧实际对应`first_air_date`字段，支持范围设定，如：`YYYY-YYYY`
#   themoviedb 详情API返回的其它一级字段
# 4. 配置多项条件时需要同时满足，一个条件需要匹配多个值是使用`,`分隔
# 5. !条件值表示排除该值

"""

DEFAULT_CATEGORY_TEMPLATE_PATH = Path(__file__).with_name("category_default.yaml")


class CategoryHelper(metaclass=WeakSingleton):
    """
    二级分类
    """

    DEFAULT_TEMPLATE_PATH = DEFAULT_CATEGORY_TEMPLATE_PATH
    def __init__(self):
        self._category_path: Path = settings.CONFIG_PATH / "category.yaml"
        self._lock = threading.RLock()
        self._categorys = {}
        self._movie_categorys = {}
        self._tv_categorys = {}
        self.init()

    def init(self):
        """
        初始化
        """
        with self._lock:
            categorys = {}
            try:
                if not self._category_path.exists():
                    shutil.copy(self.DEFAULT_TEMPLATE_PATH, self._category_path)
                with open(self._category_path, mode='r', encoding='utf-8', errors='replace') as f:
                    try:
                        yaml_loader = ruamel.yaml.YAML()
                        categorys = yaml_loader.load(f)
                    except Exception as e:
                        logger.warn(f"二级分类策略配置文件格式出现严重错误！请检查：{str(e)}")
            except Exception as err:
                logger.warn(f"二级分类策略配置文件加载出错：{str(err)}")

            # 解析失败或顶层非映射时显式重置，避免残留上一次的旧配置
            if not isinstance(categorys, dict):
                categorys = {}
            self._categorys = categorys
            self._movie_categorys = categorys.get('movie') or {}
            self._tv_categorys = categorys.get('tv') or {}
            logger.info(f"已加载二级分类策略 category.yaml")

    def load(self) -> CategoryConfig:
        """
        加载配置
        """
        config = CategoryConfig()
        if not self._category_path.exists():
            return config
        try:
            with open(self._category_path, 'r', encoding='utf-8', errors='replace') as f:
                yaml_loader = ruamel.yaml.YAML()
                data = yaml_loader.load(f)
                if data:
                    config = CategoryConfig(**data)
        except Exception as e:
            logger.error(f"Load category config failed: {e}")
        return config

    def save(self, config: CategoryConfig) -> bool:
        """
        保存配置
        """
        try:
            content = StringIO()
            content.write(HEADER_COMMENTS)
            yaml_dumper = ruamel.yaml.YAML()
            yaml_dumper.dump(config.model_dump(exclude_none=True), content)
            self.save_raw(content.getvalue())
            return True
        except Exception as e:
            logger.error(f"Save category config failed: {e}")
            return False

    def load_default_raw(self) -> str:
        """读取不可变的内置分类策略模板。"""
        with open(self.DEFAULT_TEMPLATE_PATH, mode='r', encoding='utf-8', errors='replace') as f:
            return f.read()

    def load_raw(self) -> str:
        """
        读取配置文件原文（保留注释），文件不存在时先按初始化逻辑拷贝模板
        """
        with self._lock:
            if not self._category_path.exists():
                self.init()
            with open(self._category_path, mode='r', encoding='utf-8', errors='replace') as f:
                return f.read()

    def save_raw(self, content: str) -> bool:
        """
        保存配置文件原文（保留注释），写入前将现有文件滚动备份为 category.yaml.bak；
        采用临时文件 + 原子替换避免写盘中途失败损坏原文件，失败时抛出异常原因
        """
        with self._lock:
            tmp_path = self._category_path.parent / f"{self._category_path.name}.tmp"
            try:
                if self._category_path.exists():
                    shutil.copy(self._category_path,
                                self._category_path.parent / f"{self._category_path.name}.bak")
                with open(tmp_path, 'w', encoding='utf-8') as f:
                    f.write(content)
                os.replace(tmp_path, self._category_path)
            except Exception as e:
                logger.error(f"Save raw category config failed: {e}")
                try:
                    if tmp_path.exists():
                        tmp_path.unlink()
                except OSError:
                    pass
                raise
            # 保存后重新加载配置
            self.init()
            return True

    @property
    def is_movie_category(self) -> bool:
        """
        获取电影分类标志
        """
        if self._movie_categorys:
            return True
        return False

    @property
    def is_tv_category(self) -> bool:
        """
        获取电视剧分类标志
        """
        if self._tv_categorys:
            return True
        return False

    @property
    def movie_categorys(self) -> list:
        """
        获取电影分类清单
        """
        if not self._movie_categorys:
            return []
        return list(self._movie_categorys.keys())

    @property
    def tv_categorys(self) -> list:
        """
        获取电视剧分类清单
        """
        if not self._tv_categorys:
            return []
        return list(self._tv_categorys.keys())

    def get_movie_category(self, tmdb_info) -> str:
        """
        判断电影的分类
        :param tmdb_info: 识别的TMDB中的信息
        :return: 二级分类的名称
        """
        return self.get_category(self._movie_categorys, tmdb_info)

    def get_tv_category(self, tmdb_info) -> str:
        """
        判断电视剧的分类，包括动漫
        :param tmdb_info: 识别的TMDB中的信息
        :return: 二级分类的名称
        """
        return self.get_category(self._tv_categorys, tmdb_info)

    _MAX_RANGE_SPAN = 1000

    @classmethod
    def _parse_rule_values(cls, value) -> tuple[list[str], list[str]]:
        """
        解析二级分类规则配置值为 (正项集合列表, 排除项集合列表)。
        """
        if isinstance(value, bool):
            raw_values = ["true" if value else "false"]
        elif isinstance(value, (list, tuple, set)):
            raw_values = [
                str(val).strip()
                for val in value
                if val is not None and str(val).strip()
            ]
        else:
            raw_values = [
                val.strip()
                for val in str(value).split(",")
                if val.strip()
            ]

        expanded_values = []
        for item in raw_values:
            prefix = ""
            token = item
            if token.startswith("!"):
                prefix = "!"
                token = token[1:].strip()
            if not token:
                continue
            parts = [part.strip() for part in token.split("-")]
            if (
                len(parts) == 2
                and parts[0].isdigit()
                and parts[1].isdigit()
            ):
                begin_num, end_num = int(parts[0]), int(parts[1])
                if 0 <= end_num - begin_num <= cls._MAX_RANGE_SPAN:
                    expanded_values.extend(
                        f"{prefix}{val}" for val in range(begin_num, end_num + 1)
                    )
                else:
                    expanded_values.append(f"{prefix}{token}")
            else:
                expanded_values.append(f"{prefix}{token}")

        normalized = [val.upper() for val in expanded_values]
        invert_values = [val[1:] for val in normalized if val.startswith("!")]
        include_values = [val for val in normalized if not val.startswith("!")]
        return include_values, invert_values

    @staticmethod
    def _extract_info_values(attr: str, tmdb_info: dict) -> list[str]:
        """
        从 TMDB 媒体字典中规范提取指定属性的可比对值列表。
        """
        if attr == "release_year":
            info_value = tmdb_info.get("release_date") or tmdb_info.get("first_air_date")
            if info_value:
                info_value = str(info_value)[:4]
        else:
            info_value = tmdb_info.get(attr)

        if info_value is None:
            return []
        if isinstance(info_value, bool):
            return ["TRUE" if info_value else "FALSE"]
        if attr == "production_countries":
            raw_items = info_value if isinstance(info_value, list) else [info_value]
            countries = []
            for val in raw_items:
                if isinstance(val, dict):
                    iso_code = val.get("iso_3166_1")
                    if iso_code is not None and str(iso_code).strip():
                        countries.append(str(iso_code).strip().upper())
                elif val is not None and str(val).strip():
                    countries.append(str(val).strip().upper())
            return countries
        if isinstance(info_value, list):
            return [
                str(val).strip().upper()
                for val in info_value
                if val is not None and str(val).strip()
            ]
        text = str(info_value).strip().upper()
        return [text] if text else []

    @classmethod
    def get_category(cls, categorys: Union[dict, CommentedMap], tmdb_info: dict) -> str:
        """
        根据 TMDB信息与分类配置文件进行比较，确定所属分类
        :param categorys: 分类配置
        :param tmdb_info: TMDB信息
        :return: 分类的名称
        """
        if not tmdb_info:
            return ""
        if not categorys:
            return ""

        for key, item in categorys.items():
            if not item:
                return key
            match_flag = True
            for attr, value in item.items():
                if value is None or (isinstance(value, str) and not value.strip()):
                    continue
                values, invert_values = cls._parse_rule_values(value)
                if not values and not invert_values:
                    continue
                info_values = cls._extract_info_values(attr, tmdb_info)
                info_set = set(info_values)

                if values and not set(values).intersection(info_set):
                    match_flag = False
                if invert_values and set(invert_values).intersection(info_set):
                    match_flag = False
            if match_flag:
                return key
        return ""
