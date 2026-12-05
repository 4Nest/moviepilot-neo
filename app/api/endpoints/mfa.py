"""
MFA (Multi-Factor Authentication) API 端点
包含 OTP 和 PassKey 相关功能
"""

from datetime import timedelta
import hmac
import threading
import time
from typing import Any, Annotated, Optional

from app.helper.sites import SitesHelper
from fastapi import APIRouter, Depends, HTTPException, Body, Request, Response
from sqlalchemy.ext.asyncio import AsyncSession

from app import schemas
from app.core import security
from app.core.config import settings
from app.db import get_async_db
from app.db.models.passkey import PassKey
from app.db.models.user import User
from app.db.systemconfig_oper import SystemConfigOper
from app.db.user_oper import get_current_admin, get_current_admin_async
from app.helper.passkey import (
    PassKeyHelper,
    PassKeyRegistrationOriginMismatchError,
    PassKeyRegistrationVerificationError,
    PasskeyChallengeStore,
)
from app.log import logger
from app.schemas.types import SystemConfigKey
from app.utils.otp import OtpUtils

router = APIRouter()

# 服务端短期 OTP 绑定事务（按 user_id 绑定由 /otp/generate 签发的 uri 与 secret，防客户端自造 URI 覆盖）
_OTP_SETUP_TTL_SECONDS = 300.0
_OTP_SETUP_LOCK = threading.Lock()
_OTP_SETUP_CHALLENGES: dict[int, tuple[str, str, float]] = {}


def _issue_otp_setup_challenge(user_id: int, uri: str, secret: str) -> None:
    """登记服务端签发的短期 OTP 绑定挑战，并清理已过期条目。"""
    now = time.monotonic()
    expires_at = now + _OTP_SETUP_TTL_SECONDS
    with _OTP_SETUP_LOCK:
        stale_keys = [uid for uid, (_, _, exp) in _OTP_SETUP_CHALLENGES.items() if exp <= now]
        for uid in stale_keys:
            _OTP_SETUP_CHALLENGES.pop(uid, None)
        _OTP_SETUP_CHALLENGES[int(user_id)] = (uri, secret, expires_at)


def _get_otp_setup_challenge(user_id: int) -> Optional[tuple[str, str]]:
    """读取用户当前未过期的服务端 OTP 绑定挑战。"""
    now = time.monotonic()
    with _OTP_SETUP_LOCK:
        entry = _OTP_SETUP_CHALLENGES.get(int(user_id))
        if not entry:
            return None
        uri, secret, expires_at = entry
        if expires_at <= now:
            _OTP_SETUP_CHALLENGES.pop(int(user_id), None)
            return None
        return uri, secret


def _consume_otp_setup_challenge(user_id: int) -> None:
    """验证成功后立即销毁一次性 OTP 绑定挑战。"""
    with _OTP_SETUP_LOCK:
        _OTP_SETUP_CHALLENGES.pop(int(user_id), None)


def clear_otp_setup_challenges() -> None:
    """清空服务端 OTP 绑定挑战（供单元测试隔离）。"""
    with _OTP_SETUP_LOCK:
        _OTP_SETUP_CHALLENGES.clear()

# ==================== 辅助函数 ====================


def _build_credential_list(passkeys: list[PassKey]) -> list[dict[str, Any]]:
    """
    构建凭证列表

    :param passkeys: PassKey 列表
    :return: 凭证字典列表
    """
    return (
        [
            {"credential_id": pk.credential_id, "transports": pk.transports}
            for pk in passkeys
        ]
        if passkeys
        else []
    )


def _extract_and_standardize_credential_id(credential: dict) -> str:
    """
    从凭证中提取并标准化 credential_id

    :param credential: 凭证字典
    :return: 标准化后的 credential_id
    :raises ValueError: 如果凭证无效
    """
    credential_id_raw = credential.get("id") or credential.get("rawId")
    if not credential_id_raw:
        raise ValueError("无效的凭证")
    return PassKeyHelper.standardize_credential_id(credential_id_raw)


def _verify_passkey_and_update(
    credential: dict,
    challenge: str,
    passkey: PassKey,
    expected_origin: Optional[str] = None,
    expected_rp_id: Optional[str] = None,
) -> tuple[bool, int]:
    """
    验证 PassKey 并更新使用时间和签名计数

    :param credential: 凭证字典
    :param challenge: 挑战值
    :param passkey: PassKey 对象
    :param expected_origin: 期望的源地址
    :param expected_rp_id: 期望的 RP ID
    :return: (验证是否成功, 新的签名计数)
    """
    verify_kwargs: dict[str, Any] = {}
    if expected_origin is not None:
        verify_kwargs["expected_origin"] = expected_origin
    if expected_rp_id is not None:
        verify_kwargs["expected_rp_id"] = expected_rp_id
    success, new_sign_count = PassKeyHelper.verify_authentication_response(
        credential=credential,
        expected_challenge=challenge,
        credential_public_key=passkey.public_key,
        credential_current_sign_count=passkey.sign_count,
        **verify_kwargs,
    )

    if success:
        passkey.update_last_used(db=None, sign_count=new_sign_count)

    return success, new_sign_count


# ==================== 请求模型 ====================


class OtpVerifyRequest(schemas.BaseModel):
    """OTP验证请求"""

    uri: str
    otpPassword: str
    password: Optional[str] = None


class OtpDisableRequest(schemas.BaseModel):
    """OTP禁用请求"""

    password: str


class PassKeyDeleteRequest(schemas.BaseModel):
    """PassKey删除请求"""

    passkey_id: int
    password: str


# ==================== 通用 MFA 接口 ====================


@router.get(
    "/status/{username}",
    summary="判断当前用户是否开启二次验证",
    response_model=schemas.Response,
)
async def mfa_status(
    username: str,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """
    仅允许已认证管理员查询自身 MFA 开启状态，禁止匿名枚举账号安全配置。
    """
    if username != current_user.name:
        raise HTTPException(status_code=403, detail="无权查询其他用户的二次验证状态")
    user: User = await User.async_get_by_name(db, current_user.name)
    if not user:
        return schemas.Response(success=False)

    return schemas.Response(success=bool(user.is_otp))


# ==================== OTP 相关接口 ====================


@router.post(
    "/otp/generate",
    summary="生成 OTP 验证 URI",
    response_model=schemas.Response,
    dependencies=[Depends(security.require_interactive_session)],
)
def otp_generate(
    current_user: Annotated[User, Depends(get_current_admin)],
) -> Any:
    """生成服务端绑定的短期 OTP 密钥及对应 URI"""
    if getattr(current_user, "is_otp", False):
        return schemas.Response(
            success=False,
            message="已开启二次验证，请先关闭后再重新绑定",
        )
    secret, uri = OtpUtils.generate_secret_key(current_user.name)
    if secret and uri:
        _issue_otp_setup_challenge(current_user.id, uri, secret)
    return schemas.Response(success=secret != "", data={"secret": secret, "uri": uri})


@router.post(
    "/otp/verify",
    summary="绑定并验证 OTP",
    response_model=schemas.Response,
    dependencies=[Depends(security.require_interactive_session)],
)
async def otp_verify(
    data: OtpVerifyRequest,
    request: Request = None,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """消费服务端签发的短期 OTP 绑定挑战，验证通过后正式开启 OTP 验证"""
    client_ip = security.get_client_ip(request)
    security.auth_rate_limiter.check(
        "mfa_otp",
        client_ip=client_ip,
        account=current_user.name,
    )

    if getattr(current_user, "is_otp", False):
        if not data.password or not security.verify_password(
            data.password, str(current_user.hashed_password or "")
        ):
            security.auth_rate_limiter.record_failure(
                "mfa_otp",
                client_ip=client_ip,
                account=current_user.name,
            )
            return schemas.Response(
                success=False,
                message="已开启二次验证，请先关闭或提供正确的当前登录密码",
            )

    challenge = _get_otp_setup_challenge(current_user.id)
    if not challenge:
        return schemas.Response(
            success=False,
            message="验证码绑定会话已失效，请重新生成二维码",
        )
    expected_uri, expected_secret = challenge
    if not data.uri or not hmac.compare_digest(data.uri, expected_uri):
        security.auth_rate_limiter.record_failure(
            "mfa_otp",
            client_ip=client_ip,
            account=current_user.name,
        )
        return schemas.Response(
            success=False,
            message="验证密钥无效或已过期，请重新生成二维码",
        )

    if not OtpUtils.is_legal(expected_uri, data.otpPassword):
        security.auth_rate_limiter.record_failure(
            "mfa_otp",
            client_ip=client_ip,
            account=current_user.name,
        )
        return schemas.Response(success=False, message="验证码错误")

    _consume_otp_setup_challenge(current_user.id)
    security.auth_rate_limiter.record_success(
        "mfa_otp",
        client_ip=client_ip,
        account=current_user.name,
    )
    await current_user.async_update_otp_by_name(
        db, current_user.name, True, expected_secret
    )
    return schemas.Response(success=True)


@router.post(
    "/otp/disable",
    summary="关闭当前用户的 OTP 验证",
    response_model=schemas.Response,
    dependencies=[Depends(security.require_interactive_session)],
)
async def otp_disable(
    data: OtpDisableRequest,
    request: Request = None,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """关闭当前用户的 OTP 验证功能"""
    client_ip = security.get_client_ip(request)
    security.auth_rate_limiter.check(
        "mfa_otp_disable",
        client_ip=client_ip,
        account=current_user.name,
    )
    # 验证密码
    if not security.verify_password(data.password, str(current_user.hashed_password)):
        security.auth_rate_limiter.record_failure(
            "mfa_otp_disable",
            client_ip=client_ip,
            account=current_user.name,
        )
        return schemas.Response(success=False, message="密码错误")
    security.auth_rate_limiter.record_success(
        "mfa_otp_disable",
        client_ip=client_ip,
        account=current_user.name,
    )
    _consume_otp_setup_challenge(current_user.id)
    await current_user.async_update_otp_by_name(db, current_user.name, False, "")
    return schemas.Response(success=True)


# ==================== PassKey 相关接口 ====================


class PassKeyRegistrationStart(schemas.BaseModel):
    """PassKey注册开始请求"""

    name: str = "通行密钥"


class PassKeyRegistrationFinish(schemas.BaseModel):
    """PassKey注册完成请求"""

    credential: dict
    transaction_token: str
    name: str = "通行密钥"


class PassKeyAuthenticationStart(schemas.BaseModel):
    """PassKey认证开始请求"""

    username: Optional[str] = None


class PassKeyAuthenticationFinish(schemas.BaseModel):
    """PassKey认证完成请求"""

    credential: dict
    transaction_token: str


@router.post(
    "/passkey/register/start",
    summary="开始注册 PassKey",
    response_model=schemas.Response,
    dependencies=[Depends(security.require_interactive_session)],
)
def passkey_register_start(
    current_user: Annotated[User, Depends(get_current_admin)],
    request: Request = None,
) -> Any:
    """开始注册 PassKey - 生成注册选项"""
    try:
        # 获取用户已有的PassKey
        existing_passkeys = PassKey.get_by_user_id(db=None, user_id=current_user.id)
        existing_credentials = (
            _build_credential_list(existing_passkeys) if existing_passkeys else None
        )
        expected_origin, expected_rp_id = PassKeyHelper.resolve_request_context(request)

        # 生成注册选项
        reg_kwargs: dict[str, Any] = {}
        if expected_rp_id is not None:
            reg_kwargs["rp_id"] = expected_rp_id
        options_json, challenge = PassKeyHelper.generate_registration_options(
            user_id=current_user.id,
            username=current_user.name,
            display_name=current_user.settings.get("nickname")
            if current_user.settings
            else None,
            existing_credentials=existing_credentials,
            **reg_kwargs,
        )

        transaction_token = PasskeyChallengeStore.issue(
            challenge=challenge,
            purpose="registration",
            user_id=current_user.id,
            expected_origin=expected_origin,
            expected_rp_id=expected_rp_id,
        )
        return schemas.Response(
            success=True,
            data={"options": options_json, "transaction_token": transaction_token},
        )
    except Exception as e:
        logger.error(f"生成PassKey注册选项失败: {e}")
        return schemas.Response(success=False, message=f"生成注册选项失败: {str(e)}")


@router.post(
    "/passkey/register/finish",
    summary="完成注册 PassKey",
    response_model=schemas.Response,
    dependencies=[Depends(security.require_interactive_session)],
)
def passkey_register_finish(
    passkey_req: PassKeyRegistrationFinish,
    current_user: Annotated[User, Depends(get_current_admin)],
) -> Any:
    """完成注册 PassKey - 验证并保存凭证"""
    try:
        challenge_state = PasskeyChallengeStore.consume(
            transaction_token=passkey_req.transaction_token,
            purpose="registration",
        )
        if not challenge_state or challenge_state.user_id != current_user.id:
            return schemas.Response(
                success=False,
                message="注册请求已失效，请重新发起注册",
            )

        # 验证注册响应
        verify_kwargs: dict[str, Any] = {}
        if challenge_state.expected_origin is not None:
            verify_kwargs["expected_origin"] = challenge_state.expected_origin
        if challenge_state.expected_rp_id is not None:
            verify_kwargs["expected_rp_id"] = challenge_state.expected_rp_id
        credential_id, public_key, sign_count, aaguid = (
            PassKeyHelper.verify_registration_response(
                credential=passkey_req.credential,
                expected_challenge=challenge_state.challenge,
                **verify_kwargs,
            )
        )

        # 提取transports
        transports = None
        if (
            "response" in passkey_req.credential
            and "transports" in passkey_req.credential["response"]
        ):
            transports = ",".join(passkey_req.credential["response"]["transports"])

        # 保存到数据库
        passkey = PassKey(
            user_id=current_user.id,
            credential_id=credential_id,
            public_key=public_key,
            sign_count=sign_count,
            name=passkey_req.name or "通行密钥",
            aaguid=aaguid,
            transports=transports,
        )
        passkey.create()

        logger.info(f"用户 {current_user.name} 成功注册PassKey: {passkey_req.name}")

        return schemas.Response(success=True, message="通行密钥注册成功")
    except PassKeyRegistrationOriginMismatchError:
        return schemas.Response(
            success=False,
            message="访问域名与系统配置不一致，请使用配置的域名重试",
        )
    except PassKeyRegistrationVerificationError:
        return schemas.Response(
            success=False,
            message="通行密钥注册验证失败，请重新发起注册后重试",
        )
    except Exception as e:
        logger.error(f"注册PassKey失败: {e}")
        return schemas.Response(success=False, message="通行密钥注册失败，请稍后重试")


@router.post(
    "/passkey/authenticate/start",
    summary="开始 PassKey 认证",
    response_model=schemas.Response,
)
def passkey_authenticate_start(
    passkey_req: PassKeyAuthenticationStart = Body(...),
    request: Request = None,
) -> Any:
    """开始 PassKey 认证 - 生成认证选项"""
    client_ip = security.get_client_ip(request)
    security.auth_rate_limiter.check(
        "passkey_auth",
        client_ip=client_ip,
        account=passkey_req.username,
    )
    try:
        existing_credentials = None
        user_id = None

        # 如果指定了用户名，只允许该用户的PassKey
        if passkey_req.username:
            user = User.get_by_name(db=None, name=passkey_req.username)
            existing_passkeys = (
                PassKey.get_by_user_id(db=None, user_id=user.id) if user else None
            )

            if not user or not existing_passkeys:
                security.auth_rate_limiter.record_failure(
                    "passkey_auth",
                    client_ip=client_ip,
                    account=passkey_req.username,
                )
                return schemas.Response(success=False, message="认证失败")

            existing_credentials = _build_credential_list(existing_passkeys)
            user_id = user.id

        expected_origin, expected_rp_id = PassKeyHelper.resolve_request_context(request)
        auth_kwargs: dict[str, Any] = {}
        if expected_rp_id is not None:
            auth_kwargs["rp_id"] = expected_rp_id

        # 生成认证选项
        options_json, challenge = PassKeyHelper.generate_authentication_options(
            existing_credentials=existing_credentials,
            **auth_kwargs,
        )

        transaction_token = PasskeyChallengeStore.issue(
            challenge=challenge,
            purpose="authentication",
            user_id=user_id,
            expected_origin=expected_origin,
            expected_rp_id=expected_rp_id,
        )
        return schemas.Response(
            success=True,
            data={"options": options_json, "transaction_token": transaction_token},
        )
    except HTTPException:
        raise
    except Exception as e:
        logger.error(f"生成PassKey认证选项失败: {e}")
        return schemas.Response(success=False, message="认证失败")


@router.post(
    "/passkey/authenticate/finish",
    summary="完成 PassKey 认证",
    response_model=schemas.Token,
)
def passkey_authenticate_finish(
    request: Request, response: Response, passkey_req: PassKeyAuthenticationFinish
) -> Any:
    """完成 PassKey 认证 - 验证凭证并返回 token"""
    client_ip = security.get_client_ip(request)
    security.auth_rate_limiter.check("passkey_auth", client_ip=client_ip)
    matched_username: Optional[str] = None
    try:
        challenge_state = PasskeyChallengeStore.consume(
            transaction_token=passkey_req.transaction_token,
            purpose="authentication",
        )
        if not challenge_state:
            security.auth_rate_limiter.record_failure(
                "passkey_auth", client_ip=client_ip
            )
            raise HTTPException(status_code=401, detail="认证请求已失效")

        # 提取并标准化凭证ID
        try:
            credential_id = _extract_and_standardize_credential_id(
                passkey_req.credential
            )
        except ValueError as e:
            logger.warning(f"PassKey认证失败，提供的凭证无效: {e}")
            security.auth_rate_limiter.record_failure(
                "passkey_auth", client_ip=client_ip
            )
            raise HTTPException(status_code=401, detail="认证失败")

        # 查找PassKey并获取用户
        passkey = PassKey.get_by_credential_id(db=None, credential_id=credential_id)
        user = User.get_by_id(db=None, user_id=passkey.user_id) if passkey else None
        matched_username = user.name if user else None
        if matched_username:
            security.auth_rate_limiter.check(
                "passkey_auth",
                client_ip=client_ip,
                account=matched_username,
            )
        if not passkey or not user or not user.is_active or user.name != settings.SUPERUSER:
            security.auth_rate_limiter.record_failure(
                "passkey_auth",
                client_ip=client_ip,
                account=matched_username,
            )
            raise HTTPException(status_code=401, detail="认证失败")
        if challenge_state.user_id is not None and challenge_state.user_id != user.id:
            security.auth_rate_limiter.record_failure(
                "passkey_auth",
                client_ip=client_ip,
                account=matched_username,
            )
            raise HTTPException(status_code=401, detail="认证失败")

        # 验证认证响应并更新
        verify_kwargs: dict[str, Any] = {}
        if challenge_state.expected_origin is not None:
            verify_kwargs["expected_origin"] = challenge_state.expected_origin
        if challenge_state.expected_rp_id is not None:
            verify_kwargs["expected_rp_id"] = challenge_state.expected_rp_id
        success, _ = _verify_passkey_and_update(
            credential=passkey_req.credential,
            challenge=challenge_state.challenge,
            passkey=passkey,
            **verify_kwargs,
        )

        if not success:
            security.auth_rate_limiter.record_failure(
                "passkey_auth",
                client_ip=client_ip,
                account=matched_username,
            )
            raise HTTPException(status_code=401, detail="认证失败")

        security.auth_rate_limiter.record_success(
            "passkey_auth",
            client_ip=client_ip,
            account=user.name,
        )
        logger.info(f"用户 {user.name} 通过PassKey认证成功")

        # 生成token
        level = SitesHelper().auth_level
        show_wizard = (
            not SystemConfigOper().get(SystemConfigKey.SetupWizardState)
            and not settings.ADVANCED_MODE
        )
        pwd_ver = security.compute_password_fingerprint(
            getattr(user, "hashed_password", None)
        )

        access_token = security.create_access_token(
            userid=user.id,
            username=user.name,
            super_user=user.is_superuser,
            expires_delta=timedelta(minutes=settings.ACCESS_TOKEN_EXPIRE_MINUTES),
            level=level,
            pwd_ver=pwd_ver,
        )
        security.set_or_refresh_resource_token_cookie(
            request,
            response,
            schemas.TokenPayload(
                sub=user.id,
                username=user.name,
                super_user=user.is_superuser,
                level=level,
                purpose="authentication",
            ),
            pwd_ver=pwd_ver,
        )

        return schemas.Token(
            access_token=access_token,
            token_type="bearer",
            user_id=user.id,
            user_name=user.name,
            super_user=user.is_superuser,
            avatar=user.avatar,
            level=level,
            wizard=show_wizard,
        )
    except HTTPException:
        raise
    except Exception as e:
        security.auth_rate_limiter.record_failure(
            "passkey_auth",
            client_ip=client_ip,
            account=matched_username,
        )
        logger.error(f"PassKey认证失败: {e}")
        raise HTTPException(status_code=401, detail="认证失败")


@router.get(
    "/passkey/list",
    summary="获取当前用户的 PassKey 列表",
    response_model=schemas.Response,
)
def passkey_list(
    current_user: Annotated[User, Depends(get_current_admin)],
) -> Any:
    """获取当前用户的所有 PassKey"""
    try:
        passkeys = PassKey.get_by_user_id(db=None, user_id=current_user.id)

        key_list = (
            [
                {
                    "id": pk.id,
                    "name": pk.name,
                    "created_at": pk.created_at.isoformat() if pk.created_at else None,
                    "last_used_at": pk.last_used_at.isoformat()
                    if pk.last_used_at
                    else None,
                    "aaguid": pk.aaguid,
                    "transports": pk.transports,
                }
                for pk in passkeys
            ]
            if passkeys
            else []
        )

        return schemas.Response(success=True, data=key_list)
    except Exception as e:
        logger.error(f"获取PassKey列表失败: {e}")
        return schemas.Response(success=False, message=f"获取列表失败: {str(e)}")


@router.post(
    "/passkey/delete",
    summary="删除 PassKey",
    response_model=schemas.Response,
    dependencies=[Depends(security.require_interactive_session)],
)
async def passkey_delete(
    data: PassKeyDeleteRequest,
    request: Request = None,
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """删除指定的 PassKey"""
    client_ip = security.get_client_ip(request)
    security.auth_rate_limiter.check(
        "passkey_delete",
        client_ip=client_ip,
        account=current_user.name,
    )
    try:
        # 验证密码
        if not security.verify_password(
            data.password, str(current_user.hashed_password)
        ):
            security.auth_rate_limiter.record_failure(
                "passkey_delete",
                client_ip=client_ip,
                account=current_user.name,
            )
            return schemas.Response(success=False, message="密码错误")

        security.auth_rate_limiter.record_success(
            "passkey_delete",
            client_ip=client_ip,
            account=current_user.name,
        )
        success = PassKey.delete_by_id(
            db=None, passkey_id=data.passkey_id, user_id=current_user.id
        )

        if success:
            logger.info(f"用户 {current_user.name} 删除了PassKey: {data.passkey_id}")
            return schemas.Response(success=True, message="通行密钥已删除")
        else:
            return schemas.Response(success=False, message="通行密钥不存在或无权删除")
    except HTTPException:
        raise
    except Exception as e:
        logger.error(f"删除PassKey失败: {e}")
        return schemas.Response(success=False, message=f"删除失败: {str(e)}")
