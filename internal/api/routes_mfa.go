package api

import (
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
)

func (s *Server) registerMFARoutes() {
	s.mux.HandleFunc("GET /api/v1/mfa/status/{username}", s.RequireUser(s.handleMFAStatus))
	s.mux.HandleFunc("POST /api/v1/mfa/otp/generate", s.RequireInteractiveUser(s.handleOTPGenerate))
	s.mux.HandleFunc("POST /api/v1/mfa/otp/verify", s.RequireInteractiveUser(s.handleOTPVerify))
	s.mux.HandleFunc("POST /api/v1/mfa/otp/disable", s.RequireInteractiveUser(s.handleOTPDisable))

	// PassKey 管理与认证端点
	s.mux.HandleFunc("GET /api/v1/mfa/passkey/list", s.RequireInteractiveUser(s.handlePasskeyList))
	s.mux.HandleFunc("POST /api/v1/mfa/passkey/register/start", s.RequireInteractiveUser(s.handlePasskeyRegisterStart))
	s.mux.HandleFunc("POST /api/v1/mfa/passkey/register/finish", s.RequireInteractiveUser(s.handlePasskeyRegisterFinish))
	s.mux.HandleFunc("POST /api/v1/mfa/passkey/authenticate/start", s.handlePasskeyAuthStart)
	s.mux.HandleFunc("POST /api/v1/mfa/passkey/authenticate/finish", s.handlePasskeyAuthFinish)
	s.mux.HandleFunc("POST /api/v1/mfa/passkey/delete", s.RequireInteractiveUser(s.handlePasskeyDelete))
}

func (s *Server) handleMFAStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	username := r.PathValue("username")
	if username != p.User.Name {
		writeDetailError(w, http.StatusForbidden, "无权查询其他用户的二次验证状态")
		return
	}
	u, err := s.deps.DB.GetUserByName(ctx, p.User.Name)
	if err != nil || u == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: u.IsOTP})
}

func (s *Server) handleOTPGenerate(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if p.User.IsOTP {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "已开启二次验证，请先关闭后再重新绑定"})
		return
	}
	issuer := "MoviePilot"
	if s.deps.Config != nil && s.deps.Config.Bootstrap != nil && s.deps.Config.Bootstrap.ProjectName != "" {
		issuer = s.deps.Config.Bootstrap.ProjectName
	}
	secret, uri, err := auth.GenerateOTPSecret(p.User.Name, issuer)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "生成 OTP 密钥失败")
		return
	}
	s.deps.Auth.OTPChallenges.Issue(p.User.ID, uri, secret)
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    map[string]any{"secret": secret, "uri": uri},
	})
}

func (s *Server) handleOTPVerify(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	clientIP := clientIPFromRequest(r)

	if allowed, retry := s.deps.Auth.RateLimiter.Check("mfa_otp", clientIP, p.User.Name); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeDetailError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}

	var req struct {
		URI         string `json:"uri"`
		OTPPassword string `json:"otpPassword"`
		Code        string `json:"code"`
		Password    string `json:"password,omitempty"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	otpCode := strings.TrimSpace(req.OTPPassword)
	if otpCode == "" {
		otpCode = strings.TrimSpace(req.Code)
	}

	if p.User.IsOTP && !auth.VerifyPassword(req.Password, p.User.HashedPassword) {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_otp", clientIP, p.User.Name)
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "已开启二次验证，请先关闭或提供正确的当前登录密码"})
		return
	}

	expectedURI, expectedSecret, ok := s.deps.Auth.OTPChallenges.Get(p.User.ID)
	if !ok {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "验证码绑定会话已失效，请重新生成二维码"})
		return
	}
	if req.URI != "" && subtle.ConstantTimeCompare([]byte(req.URI), []byte(expectedURI)) != 1 {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_otp", clientIP, p.User.Name)
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "验证密钥无效或已过期，请重新生成二维码"})
		return
	}
	if !auth.VerifyTOTP(expectedSecret, otpCode, time.Now().UTC()) {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_otp", clientIP, p.User.Name)
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "验证码错误"})
		return
	}

	s.deps.Auth.OTPChallenges.Consume(p.User.ID)
	s.deps.Auth.RateLimiter.RecordSuccess("mfa_otp", p.User.Name)
	if err := s.deps.DB.UpdateUserOTP(ctx, p.User.Name, true, expectedSecret); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "开启二次验证失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleOTPDisable(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	clientIP := clientIPFromRequest(r)

	if allowed, retry := s.deps.Auth.RateLimiter.Check("mfa_otp_disable", clientIP, p.User.Name); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeDetailError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}

	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	if !auth.VerifyPassword(req.Password, p.User.HashedPassword) {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_otp_disable", clientIP, p.User.Name)
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "密码错误"})
		return
	}
	s.deps.Auth.RateLimiter.RecordSuccess("mfa_otp_disable", p.User.Name)
	s.deps.Auth.OTPChallenges.Consume(p.User.ID)
	if err := s.deps.DB.UpdateUserOTP(ctx, p.User.Name, false, ""); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "关闭二次验证失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func resolveRPIDAndOrigin(r *http.Request) (rpID, origin string) {
	origin = strings.TrimSpace(r.Header.Get("Origin"))
	host := strings.TrimSpace(r.Host)
	if idx := strings.LastIndex(host, ":"); idx > 0 {
		host = host[:idx]
	}
	rpID = strings.Trim(host, "[]")
	if rpID == "" {
		rpID = "localhost"
	}
	if origin == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		origin = scheme + "://" + r.Host
	}
	return rpID, origin
}

func (s *Server) handlePasskeyList(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	list, err := s.deps.DB.ListPassKeysByUserID(r.Context(), p.User.ID)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询 PassKey 失败")
		return
	}
	if list == nil {
		list = []*db.PassKey{}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: list})
}

func (s *Server) handlePasskeyRegisterStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	rpID, origin := resolveRPIDAndOrigin(r)
	ch := s.deps.Auth.PasskeyChallenges.Issue("register", p.User.ID, p.User.Name, rpID, origin)

	existing, _ := s.deps.DB.ListPassKeysByUserID(ctx, p.User.ID)
	excludeCreds := make([]map[string]any, 0, len(existing))
	for _, pk := range existing {
		excludeCreds = append(excludeCreds, map[string]any{
			"id":   pk.CredentialID,
			"type": "public-key",
		})
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"transaction_token": ch.Token,
			"options": map[string]any{
				"challenge": ch.Challenge,
				"rp": map[string]any{
					"name": s.deps.Config.Bootstrap.ProjectName,
					"id":   rpID,
				},
				"user": map[string]any{
					"id":          base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.User.ID, 10))),
					"name":        p.User.Name,
					"displayName": p.User.Name,
				},
				"pubKeyCredParams":   []map[string]any{{"type": "public-key", "alg": -7}},
				"excludeCredentials": excludeCreds,
				"timeout":            60000,
			},
		},
	})
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)

	var req struct {
		TransactionToken string         `json:"transaction_token"`
		Name             string         `json:"name"`
		Credential       map[string]any `json:"credential"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	ch, ok := s.deps.Auth.PasskeyChallenges.Consume(req.TransactionToken, "register")
	if !ok || ch.UserID != p.User.ID {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "注册挑战已过期或无效"})
		return
	}
	rawID, _ := req.Credential["id"].(string)
	if rawID == "" {
		rawID, _ = req.Credential["rawId"].(string)
	}
	credID, err := auth.StandardizeCredentialID(rawID)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	respMap, _ := req.Credential["response"].(map[string]any)
	clientDataB64, _ := respMap["clientDataJSON"].(string)
	if _, err := auth.VerifyClientDataJSON(clientDataB64, "webauthn.create", ch.Challenge, ch.Origin); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	pubKey, _ := respMap["publicKey"].(string)
	if pubKey == "" {
		pubKey, _ = respMap["attestationObject"].(string)
	}
	if pubKey == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少凭证公钥信息"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "通行密钥"
	}
	pk, err := s.deps.DB.CreatePassKey(ctx, &db.PassKey{
		UserID:       p.User.ID,
		CredentialID: credID,
		PublicKey:    pubKey,
		Name:         name,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "保存 PassKey 失败"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: pk})
}

func (s *Server) handlePasskeyAuthStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rpID, origin := resolveRPIDAndOrigin(r)
	var req struct {
		Username string `json:"username,omitempty"`
	}
	_ = decodeJSONBody(r, &req)

	targetName := strings.TrimSpace(req.Username)
	if targetName == "" {
		targetName = s.deps.Config.Bootstrap.Superuser
	}
	user, err := s.deps.DB.GetUserByName(ctx, targetName)
	if err != nil || user == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到可用通行密钥"})
		return
	}
	pks, _ := s.deps.DB.ListPassKeysByUserID(ctx, user.ID)
	if len(pks) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到可用通行密钥"})
		return
	}
	ch := s.deps.Auth.PasskeyChallenges.Issue("authenticate", user.ID, user.Name, rpID, origin)
	allow := make([]map[string]any, 0, len(pks))
	for _, pk := range pks {
		allow = append(allow, map[string]any{"id": pk.CredentialID, "type": "public-key"})
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"transaction_token": ch.Token,
			"options": map[string]any{
				"challenge":        ch.Challenge,
				"rpId":             rpID,
				"allowCredentials": allow,
				"timeout":          60000,
			},
		},
	})
}

func (s *Server) handlePasskeyAuthFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	clientIP := clientIPFromRequest(r)
	if allowed, retry := s.deps.Auth.RateLimiter.Check("mfa_passkey", clientIP, ""); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeDetailError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}

	var req struct {
		TransactionToken string         `json:"transaction_token"`
		Credential       map[string]any `json:"credential"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	ch, ok := s.deps.Auth.PasskeyChallenges.Consume(req.TransactionToken, "authenticate")
	if !ok {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_passkey", clientIP, "")
		writeDetailError(w, http.StatusUnauthorized, "认证挑战已过期或无效")
		return
	}

	rawID, _ := req.Credential["id"].(string)
	if rawID == "" {
		rawID, _ = req.Credential["rawId"].(string)
	}
	credID, err := auth.StandardizeCredentialID(rawID)
	if err != nil {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_passkey", clientIP, ch.Username)
		writeDetailError(w, http.StatusUnauthorized, "无效的通行密钥凭证")
		return
	}
	pk, err := s.deps.DB.GetPassKeyByCredentialID(ctx, credID)
	if err != nil || pk == nil || pk.UserID != ch.UserID {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_passkey", clientIP, ch.Username)
		writeDetailError(w, http.StatusUnauthorized, "通行密钥不存在或与账号不匹配")
		return
	}
	respMap, _ := req.Credential["response"].(map[string]any)
	cdB64, _ := respMap["clientDataJSON"].(string)
	authB64, _ := respMap["authenticatorData"].(string)
	sigB64, _ := respMap["signature"].(string)

	newCount, err := auth.VerifyPasskeyAssertion(cdB64, authB64, sigB64, ch.Challenge, ch.Origin, ch.RPID, pk.PublicKey, pk.SignCount)
	if err != nil {
		s.deps.Auth.RateLimiter.RecordFailure("mfa_passkey", clientIP, ch.Username)
		writeDetailError(w, http.StatusUnauthorized, err.Error())
		return
	}

	user, err := s.deps.DB.GetUserByID(ctx, pk.UserID)
	if err != nil || user == nil || !user.IsActive {
		writeDetailError(w, http.StatusUnauthorized, "用户不存在或已禁用")
		return
	}
	_ = s.deps.DB.UpdatePassKeyUsage(ctx, pk.ID, newCount)
	s.deps.Auth.RateLimiter.RecordSuccess("mfa_passkey", user.Name)

	level := s.deps.Auth.CurrentAuthLevel(ctx)
	pwdVer := auth.ComputePasswordFingerprint(s.deps.Config.Bootstrap.SecretKey, user.HashedPassword)
	ttl := time.Duration(s.deps.Config.Bootstrap.AccessTokenExpireMinutes) * time.Minute
	accessToken, err := s.deps.Auth.CreateToken(user.ID, user.Name, user.IsSuperuser, level, auth.PurposeAuthentication, pwdVer, ttl)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "签发令牌失败")
		return
	}
	s.deps.Auth.SetOrRefreshResourceCookie(r, w, &auth.TokenPayload{
		Sub: user.ID, Username: user.Name, SuperUser: user.IsSuperuser, Level: level, Purpose: auth.PurposeAuthentication, PwdVer: pwdVer,
	}, pwdVer)

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": accessToken,
		"token_type":   "bearer",
		"user_id":      user.ID,
		"user_name":    user.Name,
		"super_user":   user.IsSuperuser,
		"avatar":       user.Avatar,
		"level":        level,
	})
}

func (s *Server) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	var req struct {
		PasskeyID int64  `json:"passkey_id"`
		ID        int64  `json:"id"`
		Password  string `json:"password"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	pkID := req.PasskeyID
	if pkID <= 0 {
		pkID = req.ID
	}
	if !auth.VerifyPassword(req.Password, p.User.HashedPassword) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "密码错误"})
		return
	}
	deleted, err := s.deps.DB.DeletePassKeyByID(ctx, pkID, p.User.ID)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除 PassKey 失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: deleted})
}
