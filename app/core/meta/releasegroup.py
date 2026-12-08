from typing import Optional

import regex as re

from app.helper.words import WordsHelper
from app.log import logger
from app.schemas.types import SystemConfigKey
from app.utils.singleton import Singleton


_AT_INVALID_CHAR_RE = re.compile(r'[/\\:*?"<>|\s@&]')
_AT_ENCODER_TECH_RE = re.compile(
    r"^(?:"
    r"DIY|"
    r"\d+|"
    r"\d{3,4}[pi]|[248]K|\d{3,4}x\d{3,4}|UHD|FHD|QHD|HD|SD|"
    r"H\.?26[45]|x\.?26[45]|HEVC|AVC|AV1|VP9|VC-?1|MPEG-?[24]?|Xvid|DivX|"
    r"\d{1,2}bits?|Hi10P?|Ma10p|\d{2,3}fps|"
    r"AAC\d*|FLAC|AC3|EAC3|DDP\d*|DD\+\d*|DD\d*|DTS|DTSHD|DTS-?HD|MA|HR|"
    r"TrueHD|Atmos|LPCM|OPUS|Vorbis|MP3|ALAC|AV[3S]A|\dAudios?|"
    r"HDR\d*|HDR10\+|HDR10P|HDR10Plus|HDRVivid|Dolby|DolbyVision|DoVi|DV|HLG|SDR|3D|HQ|EDR|VIVID|"
    r"WEB-?DL|WEB|DL|WEBRip|Blu-?Ray|Blu|Ray|BDRip|BDRemux|BD|DVD|DVDRip|HDTV|UHDTV|HDRip|REMUX|SDTV|"
    r"REPACK|PROPER|RERIP|UNCUT|UNRATED|EXTENDED|INTERNAL|COMPLETE|LIMITED|"
    r"MKV|MP4|AVI|TS|ISO|ASS|SRT|PGS|SUP|"
    r"CHS|CHT|SC|TC|GB|BIG5|JPSC|JPTC|JPN|ENG"
    r")$",
    re.IGNORECASE,
)
_AT_COMPOUND_TECH_PREFIX_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:WEB|Blu|DTS|H|x)[-._]$",
    re.IGNORECASE,
)


class ReleaseGroupsMatcher(metaclass=Singleton):
    """
    识别制作组、字幕组
    """
    # 内置组
    RELEASE_GROUPS: dict = {
        "0ff": ['FF(?:(?:A|WE)B|CD|E(?:DU|B)|TV)'],
        "1pt": [],
        "52pt": [],
        "audiences": ['Audies', 'AD(?:Audio|E(?:book|)|Music|Web)'],
        "azusa": [],
        "beitai": ['BeiTai'],
        "btschool": ['Bts(?:CHOOL|HD|PAD|TV)', 'Zone'],
        "carpt": ['CarPT'],
        "chdbits": ['CHD(?:Bits|PAD|(?:|HK)TV|WEB|)', 'StBOX', 'OneHD', 'Lee', 'xiaopie'],
        "discfan": [],
        "dragonhd": [],
        "eastgame": ['(?:(?:iNT|(?:HALFC|Mini(?:S|H|FH)D))-|)TLF'],
        "filelist": [],
        "gainbound": ['(?:DG|GBWE)B'],
        "hares": ['Hares(?:(?:M|T)V|Web|)'],
        "hd4fans": [],
        "hdarea": ['HDA(?:pad|rea|TV)', 'EPiC'],
        "hdatmos": [],
        "hdbd": [],
        "hdchina": ['HDC(?:hina|TV|)', 'k9611', 'tudou', 'iHD'],
        "hddolby": ['D(?:ream|BTV)', '(?:HD|QHstudI)o'],
        "hdfans": ['beAst(?:TV|)'],
        "hdhome": ['HDH(?:ome|Pad|TV|WEB|)'],
        "hdpt": ['HDPT(?:Web|)'],
        "hdsky": ['HDS(?:ky|TV|Pad|WEB|)', 'AQLJ'],
        "hdtime": [],
        "HDU": [],
        "hdvideo": [],
        "hdzone": ['HDZ(?:one|)'],
        "hhanclub": ['HHWEB'],
        "hitpt": [],
        "htpt": ['HTPT'],
        "iptorrents": [],
        "joyhd": [],
        "keepfrds": ['FRDS', 'Yumi', 'cXcY'],
        "lemonhd": ['L(?:eague(?:(?:C|H)D|(?:M|T)V|NF|WEB)|HD)', 'i18n', 'CiNT'],
        "mteam": ['MTeam(?:TV|)', 'MPAD', 'MWeb'],
        "nanyangpt": [],
        "nicept": [],
        "oshen": [],
        "ourbits": ['Our(?:Bits|TV)', 'FLTTH', 'Ao', 'PbK', 'MGs', 'iLove(?:HD|TV)'],
        "panda": ['Panda', 'AilMWeb'],
        "piggo": ['PiGo(?:NF|(?:H|WE)B)'],
        "ptchina": [],
        "pterclub": ['PTer(?:DIY|Game|(?:M|T)V|WEB|)'],
        "pthome": ['PTH(?:Audio|eBook|music|ome|tv|WEB|)'],
        "ptmsg": [],
        "ptsbao": ['PTsbao', 'OPS', 'F(?:Fans(?:AIeNcE|BD|D(?:VD|IY)|TV|WEB)|HDMv)', 'SGXT'],
        "pttime": [],
        "putao": ['PuTao'],
        "soulvoice": [],
        "springsunday": ['CMCT(?:V|)'],
        "sharkpt": ['Shark(?:WEB|DIY|TV|MV|)'],
        "tccf": [],
        "tjupt": ['TJUPT'],
        "totheglory": ['TTG', 'WiKi', 'NGB', 'DoA', '(?:ARi|ExRE)N'],
        "U2": ['U2'],
        "ultrahd": [],
        "others": ['B(?:MDru|eyondHD|TN)', 'C(?:fandora|trlhd|MRG|HORTLE)', 'DON', 'EDITH', 'EPSiLON', 'EVO', 'FLUX',
                   'F(?:raMeSToR|ULLBRUTALiTY)', 'HONE(?:yG|)', 'Kitsune', 'MMR',
                   'N(?:oGroup|T(?:b|G))', 'PandaMoon', 'playWEB', 'RAWR', 'SMURF',
                   'T(?:EPES|MT|aengoo|rollHD)', 'VARYG', 'ZmWeb'],
        "anime": ['ANi', 'HYSUB', 'KTXP', 'LoliHouse', 'MCE', 'Nekomoe kissaten', 'SweetSub', 'MingY',
                  '(?:Lilith|NC)-Raws', '织梦字幕组', '枫叶字幕组', '猎户手抄部', '喵萌奶茶屋', '漫猫字幕社',
                  '霜庭云花Sub', '北宇治字幕组', '氢气烤肉架', '云歌字幕组', '萌樱字幕组', '极影字幕社',
                  '悠哈璃羽字幕社',
                  '❀拨雪寻春❀', '沸羊羊(?:制作|字幕组)', '(?:桜|樱)都字幕组'],
        "forge": ['FROG(?:E|Web|)'],
        "ubits": ['UB(?:its|WEB|TV)'],
    }

    def __init__(self):
        release_groups = []
        for site_groups in self.RELEASE_GROUPS.values():
            for release_group in site_groups:
                release_groups.append(release_group)
        self.__release_groups = '|'.join(release_groups)
        self.__groups_re_cache = {}

    @staticmethod
    def _sanitize_group_pattern(pattern: str) -> Optional[str]:
        """
        校验单条制作组规则正则；非法正则自动转义为字面量，避免解析崩溃或连坐其余制作组。
        """
        if not pattern:
            return None
        try:
            re.compile(r"(?:%s)" % pattern, re.I)
            return pattern
        except re.error:
            escaped = re.escape(pattern)
            try:
                re.compile(r"(?:%s)" % escaped, re.I)
                logger.warn(f"制作组正则语法非法，已降级为字面量匹配：{pattern}")
                return escaped
            except re.error:
                logger.warn(f"忽略无法编译的制作组规则：{pattern}")
                return None

    def get_release_groups(self) -> str:
        """
        返回内置与用户自定义制作组组成的匹配规则。
        """
        raw_custom_groups = list(filter(None, WordsHelper.get_merged_words(SystemConfigKey.CustomReleaseGroups)))
        custom_release_groups = [
            sanitized
            for item in raw_custom_groups
            if (sanitized := self._sanitize_group_pattern(item))
        ]
        if custom_release_groups:
            custom_release_groups_str = '|'.join(custom_release_groups)
            return f"{self.__release_groups}|{custom_release_groups_str}"
        return self.__release_groups

    @staticmethod
    def _split_top_level_alternation(pattern: str) -> list[str]:
        """
        仅按顶层 `|` 拆分制作组正则，保留合法分组与字符类，同时防止未闭合括号吞掉后续分支。
        """
        length = len(pattern)
        parts: list[str] = []
        start = 0
        idx = 0
        paren_depth = 0
        while idx < length:
            ch = pattern[idx]
            if ch == "\\":
                idx += 2
                continue
            if ch == "[":
                end_idx = idx + 1
                closed = False
                while end_idx < length:
                    if pattern[end_idx] == "\\":
                        end_idx += 2
                        continue
                    if pattern[end_idx] == "]":
                        closed = True
                        break
                    end_idx += 1
                if closed:
                    idx = end_idx + 1
                    continue
            elif ch == "(":
                probe_idx = idx + 1
                depth = 1
                in_class = False
                while probe_idx < length and depth > 0:
                    if pattern[probe_idx] == "\\":
                        probe_idx += 2
                        continue
                    if in_class:
                        if pattern[probe_idx] == "]":
                            in_class = False
                    elif pattern[probe_idx] == "[":
                        in_class = True
                    elif pattern[probe_idx] == "(":
                        depth += 1
                    elif pattern[probe_idx] == ")":
                        depth -= 1
                    probe_idx += 1
                if depth == 0:
                    paren_depth += 1
            elif ch == ")":
                paren_depth = max(0, paren_depth - 1)
            elif ch == "|" and paren_depth == 0:
                parts.append(pattern[start:idx])
                start = idx + 1
            idx += 1
        parts.append(pattern[start:])
        return parts

    def __get_groups_re(self, groups: str):
        """
        发布组规则通常很长，按规则文本缓存编译结果，避免每个标题都重复编译。
        """
        if groups in self.__groups_re_cache:
            return self.__groups_re_cache[groups]
        try:
            groups_re = re.compile(
                r"(?<=[-@\[￡【&])(?:(?:%s))(?=$|[@.\s\]\[】&]|-(?:Part|CD|Disc|DVD)(?:\d+|[ABC]|I{1,3})(?![A-Za-z0-9]))" % groups,
                re.I,
            )
        except re.error:
            sanitized_parts = [
                sanitized
                for part in self._split_top_level_alternation(groups)
                if (sanitized := self._sanitize_group_pattern(part))
            ]
            if sanitized_parts:
                try:
                    groups_re = re.compile(
                        r"(?<=[-@\[￡【&])(?:(?:%s))(?=$|[@.\s\]\[】&]|-(?:Part|CD|Disc|DVD)(?:\d+|[ABC]|I{1,3})(?![A-Za-z0-9]))" % "|".join(sanitized_parts),
                        re.I,
                    )
                except re.error as err:
                    logger.warn(f"制作组正则编译失败，已跳过匹配：{err}")
                    groups_re = None
            else:
                groups_re = None
        self.__groups_re_cache[groups] = groups_re
        return groups_re

    def match(self, title: Optional[str] = None, groups: Optional[str] = None) -> str:
        """
        :param title: 资源标题或文件名
        :param groups: 制作组/字幕组
        :return: 匹配结果
        """
        if not title:
            return ""
        if not groups:
            groups = self.get_release_groups()
        title = f"{title} "
        groups_re = self.__get_groups_re(groups)
        if not groups_re:
            return ""
        unique_groups = set()
        resource_team = ""
        previous_end = None
        for match in groups_re.finditer(title):
            item_str = match.group()
            item_key = item_str.casefold()
            if item_key in unique_groups:
                continue
            if resource_team:
                between_groups = title[previous_end:match.start()]
                # 只有直接相连的组名沿用分隔符并折叠多余空白，独立标签仍按原有方式合并。
                sep = between_groups.strip()
                resource_team += sep if sep in ("&", "@") else "@"
            resource_team += item_str
            previous_end = match.end()
            unique_groups.add(item_key)

        return self.original_joint_group(title, resource_team) or resource_team

    @staticmethod
    def _is_valid_at_encoder(encoder: str, prefix_context: str = "") -> bool:
        """
        判断 @ 左侧前缀是否为合法压制者名称，排除 DIY 与常见技术标签。
        """
        cleaned = encoder.strip()
        if not cleaned or _AT_INVALID_CHAR_RE.search(cleaned):
            return False
        if _AT_ENCODER_TECH_RE.fullmatch(cleaned):
            return False
        if prefix_context and _AT_COMPOUND_TECH_PREFIX_RE.search(prefix_context):
            return False
        return True

    @staticmethod
    def original_at_group(title: Optional[str], resource_team: Optional[str]) -> Optional[str]:
        """
        从原标题中提取紧邻在已识别已知官组左侧的 <encoder>@<group> 原始大小写组合。
        排除 DIY 及分辨率/编解码/HDR/WEB-DL 等技术词，不触碰官组在左的 CMCT@制作者。
        """
        if not title or not resource_team or "@" not in title:
            return None
        members = [group.strip() for group in re.split(r"[@&]", resource_team) if group.strip()]
        if not members:
            return None
        # 按长度降序匹配，避免短组名抢先截断长组名（如 ADE vs ADEbook）。
        unique_members = sorted(set(members), key=len, reverse=True)
        member_pattern = "(?:" + "|".join(re.escape(member) for member in unique_members) + ")"
        hyphen_member_suffixes = {
            member.rsplit("-", 1)[-1].casefold()
            for member in unique_members
            if "-" in member
        }
        at_pattern = re.compile(
            rf"(?:"
            rf"[\[【](?P<br_encoder>[^\[\]【】\s@&/\\:*?\"<>|]+)@(?P<br_group>{member_pattern})[\]】]"
            rf"|"
            rf"(?:^|(?P<sep>[-.\s\[￡【(]))(?P<encoder>[A-Za-z0-9_#\u00b2\u00b3\u00b9\u2070-\u2079\u4e00-\u9fff]+)"
            rf"@(?P<group>{member_pattern})"
            rf"(?=$|[.\s\]\[】【&)_]|-(?:v\d+|fix|(?:Part|CD|Disc|DVD)(?:\d+|[ABC]|I{{1,3}}))(?![A-Za-z0-9]))"
            rf")",
            re.I,
        )
        best_match = None
        for match in at_pattern.finditer(title):
            if match.group("br_encoder") is not None:
                encoder = match.group("br_encoder")
                group = match.group("br_group")
                prefix_context = ""
            else:
                encoder = match.group("encoder")
                group = match.group("group")
                encoder_start = match.start("encoder")
                prefix_context = title[:encoder_start]
                # 避免将 A&B-C@Group 形式的联合组截断成 C@Group。
                if encoder.casefold() in hyphen_member_suffixes:
                    token_head = re.split(r"[\s\[【(]", prefix_context)[-1]
                    if "&" in token_head:
                        continue
            if not ReleaseGroupsMatcher._is_valid_at_encoder(encoder, prefix_context):
                continue
            if encoder.casefold() == group.casefold():
                continue
            best_match = f"{encoder}@{group}"
        return best_match

    @staticmethod
    def original_joint_group(title: Optional[str], resource_team: Optional[str]) -> Optional[str]:
        """
        验证原标题中的联合组标签或连续组名，保留 & 并补足标签中的未知成员。
        """
        if not title or not resource_team or "&" not in title:
            return None
        groups = {group.strip().casefold() for group in re.split(r"[@&]", resource_team) if group.strip()}
        if not groups:
            return None
        for match in re.finditer(r"\[([^\[\]]+&[^\[\]]+)\]|【([^【】]+&[^【】]+)】", title):
            original_group = re.sub(r"\s+", " ", (match.group(1) or match.group(2)).strip())
            members = [member.strip().casefold() for member in re.split(r"[@&]", original_group)]
            # 标签必须包含全部已识别组名，避免从字幕或技术标签中补出制作组。
            if all(members) and groups.issubset(members) and not re.search(r'[/\\:*?"<>|]', original_group):
                return original_group
        if len(groups) > 1:
            # 文件名末尾的 A&B 没有括号，也须从连续组名中恢复真实分隔符并折叠多余空白。
            member_pattern = "(?:" + "|".join(re.escape(group) for group in groups) + ")"
            for match in re.finditer(
                rf"(?<!\w){member_pattern}(?:\s*[@&]\s*{member_pattern})+(?![\w-])", title, re.I,
            ):
                original_group = re.sub(r"\s*([@&])\s*", r"\1", match.group().strip())
                members = {member.strip().casefold() for member in re.split(r"[@&]", original_group)}
                if "&" in original_group and groups.issubset(members):
                    return original_group
        return None
