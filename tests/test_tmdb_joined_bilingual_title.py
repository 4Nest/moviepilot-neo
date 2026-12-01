import asyncio
from pathlib import Path
from typing import Optional
from unittest.mock import AsyncMock, Mock

import pytest

from app.core.metainfo import MetaInfoPath
from app.modules.themoviedb import TheMovieDbModule
from app.schemas.types import MediaType


def _build_module() -> TheMovieDbModule:
    module = TheMovieDbModule()
    module.cache = Mock()
    module.cache.get.return_value = None
    module.tmdb = Mock()
    module.tmdb.match = Mock(return_value=None)
    module.tmdb.async_match = AsyncMock(return_value=None)
    module.tmdb.get_info = Mock(return_value=None)
    module.tmdb.async_get_info = AsyncMock(return_value=None)
    module.category = Mock()
    module.category.get_tv_category.return_value = ""
    module.category.get_movie_category.return_value = ""
    return module


@pytest.mark.parametrize("use_async", [False, True])
@pytest.mark.parametrize(
    ("title", "matched_name", "expected_names"),
    [
        (
            "虚构远征The.Great.Unknown",
            "The Great Unknown",
            ["虚构远征The", "Great Unknown", "虛構遠征The", "The Great Unknown"],
        ),
        (
            "虛構遠征The.Great.Unknown",
            "虚构远征",
            ["虛構遠征The", "虚构远征The", "Great Unknown", "The Great Unknown", "虛構遠征", "虚构远征"],
        ),
        (
            "虚构远征An.Ocean.Away",
            "An Ocean Away",
            ["虚构远征An", "Ocean Away", "虛構遠征An", "An Ocean Away"],
        ),
        (
            "虚构远征A.New.World",
            "A New World",
            ["虚构远征A", "New World", "虛構遠征A", "A New World"],
        ),
        ("虚构远征The.Great.Unknown", "虚构远征The", ["虚构远征The"]),
        ("虚构远征The.Great.Unknown", "Great Unknown", ["虚构远征The", "Great Unknown"]),
        ("虚构远征.The.Great.Unknown", None, ["虚构远征", "The Great Unknown", "虛構遠征"]),
        ("虚构远征Plus.Great.Unknown", None, ["虚构远征Plus", "Great Unknown", "虛構遠征Plus"]),
        ("虚构远征The", None, ["虚构远征The", "虛構遠征The"]),
        ("虚构远征The.Great", None, ["虚构远征The", "Great", "虛構遠征The"]),
    ],
)
def test_recognize_joined_bilingual_title_fallback(
    use_async: bool,
    title: str,
    matched_name: Optional[str],
    expected_names: list[str],
) -> None:
    """
    中英文紧贴时补试完整英文名和去掉冠词的中文名，原候选命中则不回退。
    """
    module = _build_module()
    meta = MetaInfoPath(Path(f"{title}.2026.S01E21.2160p.WEB-DL.H265.mkv"))
    info = {
        "id": 20,
        "media_type": MediaType.TV,
        "name": "虚构远征",
        "first_air_date": "2026-01-01",
        "genres": [{"id": 18, "name": "剧情"}],
    }

    def match(name: str, **kwargs: object) -> Optional[dict[str, object]]:
        assert kwargs["mtype"] == MediaType.TV
        if "year" in kwargs:
            assert (kwargs["year"], kwargs["season_number"]) == ("2026", 1)
        else:
            assert kwargs["soft_year"] == "2026"
        return info if name == matched_name else None

    if use_async:
        client = module.tmdb.async_match = AsyncMock(side_effect=match)
        result = asyncio.run(
            module.async_recognize_media(meta=meta, source="themoviedb", cache=False)
        )
    else:
        client = module.tmdb.match
        client.side_effect = match
        result = module.recognize_media(meta=meta, source="themoviedb", cache=False)

    assert list(dict.fromkeys(query.kwargs["name"] for query in client.call_args_list)) == expected_names
    assert (meta.year, meta.begin_season, meta.begin_episode) == ("2026", 1, 21)
    if matched_name:
        assert result is not None
        assert result.tmdb_id == 20
    else:
        assert result is None
