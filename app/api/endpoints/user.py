import base64
import re
from typing import Annotated, Any, Union

from fastapi import APIRouter, Body, Depends, UploadFile, File, HTTPException
from sqlalchemy.ext.asyncio import AsyncSession

from app import schemas
from app.core.security import (
    get_password_hash,
    require_interactive_session,
    revoke_user_tokens,
    verify_password,
)
from app.db import get_async_db
from app.db.models.user import User
from app.db.user_oper import (
    get_current_active_user,
    get_current_active_user_async,
    get_current_admin_async,
)
from app.db.userconfig_oper import UserConfigOper
from app.helper.image import ImageHelper

router = APIRouter()

_MAX_AVATAR_BYTES = 2 * 1024 * 1024


@router.get("/current", summary="当前登录用户信息", response_model=schemas.User)
async def read_current_user(
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """
    当前登录用户信息
    """
    return current_user


@router.put(
    "/current",
    summary="更新当前用户资料",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def update_current_user(
    *,
    db: AsyncSession = Depends(get_async_db),
    user_in: schemas.UserProfileUpdate,
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """
    更新当前登录用户（canonical admin）的资料。

    只接受 email/password/avatar/nickname/settings，请求体夹带
    name/is_active/is_superuser/permissions/id 等字段将被请求校验拒绝。
    修改密码时强制要求提供并校验当前登录密码，并在更新后吊销旧 JWT 令牌。
    """
    user_info = user_in.model_dump(exclude_unset=True)
    current_password = user_info.pop("current_password", None)
    password_changed = False
    if user_info.get("password"):
        if not current_password or not verify_password(
            current_password, str(getattr(current_user, "hashed_password", "") or "")
        ):
            return schemas.Response(
                success=False,
                message="当前登录密码错误",
            )
        # 正则表达式匹配密码包含字母、数字、特殊字符中的至少两项
        pattern = r"^(?![a-zA-Z]+$)(?!\d+$)(?![^\da-zA-Z\s]+$).{6,50}$"
        if not re.match(pattern, user_info["password"]):
            return schemas.Response(
                success=False,
                message="密码需要同时包含字母、数字、特殊字符中的至少两项，且长度大于6位",
            )
        user_info["hashed_password"] = get_password_hash(user_info["password"])
        password_changed = True
    user_info.pop("password", None)
    # 昵称写入个性化设置，与既有 settings 合并
    nickname = user_info.pop("nickname", None)
    if nickname is not None:
        settings_value = dict(user_info.get("settings") or current_user.settings or {})
        settings_value["nickname"] = nickname
        user_info["settings"] = settings_value
    if not user_info:
        return schemas.Response(success=True)
    await current_user.async_update(db, user_info)
    if password_changed:
        revoke_user_tokens(
            user_id=getattr(current_user, "id", None),
            username=getattr(current_user, "name", None),
        )
    return schemas.Response(success=True)


@router.post(
    "/current/avatar",
    summary="上传当前用户头像",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def upload_avatar(
    db: AsyncSession = Depends(get_async_db),
    file: UploadFile = File(...),
    current_user: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """
    上传当前登录用户头像（限制最大 2MB，通过 Pillow 校验真实图片 MIME 并正确编码 Data URI）
    """
    raw_bytes = await file.read(_MAX_AVATAR_BYTES + 1)
    if not raw_bytes:
        return schemas.Response(success=False, message="头像文件不能为空")
    if len(raw_bytes) > _MAX_AVATAR_BYTES:
        return schemas.Response(success=False, message="头像文件大小不能超过 2MB")
    mime_type = ImageHelper.get_image_mime_type(raw_bytes)
    if not mime_type:
        return schemas.Response(success=False, message="不支持的头像图片格式")
    file_base64 = base64.b64encode(raw_bytes).decode("ascii")
    await current_user.async_update(db, {"avatar": f"data:{mime_type};base64,{file_base64}"})
    return schemas.Response(success=True, data={"filename": file.filename})


@router.get("/config/{key}", summary="查询用户配置", response_model=schemas.Response)
def get_config(key: str, current_user: User = Depends(get_current_active_user)):
    """
    查询用户配置
    """
    value = UserConfigOper().get(username=current_user.name, key=key)
    return schemas.Response(success=True, data={"value": value})


@router.post("/config/{key}", summary="更新用户配置", response_model=schemas.Response)
def set_config(
    key: str,
    value: Annotated[Union[list, dict, bool, int, str] | None, Body()] = None,
    current_user: User = Depends(get_current_active_user),
):
    """
    更新用户配置
    """
    UserConfigOper().set(username=current_user.name, key=key, value=value)
    return schemas.Response(success=True)


@router.get("/", summary="兼容客户端的当前账号列表", response_model=list[schemas.User])
async def read_users(
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """兼容客户端用户列表请求，仅返回已通过鉴权的当前管理员。"""
    return [current_user]


@router.get("/{user_name}", summary="按名称读取当前账号", response_model=schemas.User)
async def read_user_by_name(
    user_name: str,
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """兼容客户端按用户名刷新资料，不提供其它账号的查询能力。"""
    if user_name != current_user.name:
        raise HTTPException(status_code=404, detail="用户不存在")
    return current_user
