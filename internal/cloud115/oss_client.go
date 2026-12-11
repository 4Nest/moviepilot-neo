package cloud115

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// OSSCredentials 表示 115 /open/upload/get_token 返回的阿里云 OSS STS 临时凭证。
type OSSCredentials struct {
	Endpoint        string `json:"endpoint"`
	AccessKeyID     string `json:"AccessKeyId"`
	AccessKeySecret string `json:"AccessKeySecret"`
	SecurityToken   string `json:"SecurityToken"`
}

// OSSPart 表示一个已上传的分片信息。
type OSSPart struct {
	PartNumber int    `xml:"PartNumber" json:"part_number"`
	ETag       string `xml:"ETag" json:"etag"`
	Size       int64  `xml:"Size" json:"size"`
}

// OSSError 表示阿里云 OSS 返回的 XML 结构化错误。
type OSSError struct {
	Status  int
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func (e *OSSError) Error() string {
	return fmt.Sprintf("oss error status=%d code=%s message=%s", e.Status, e.Code, e.Message)
}

// OSSClient 是纯 Go 标准库实现的轻量阿里云 OSS V1 HMAC-SHA1 客户端（零第三方 OSS SDK）。
type OSSClient struct {
	cred       OSSCredentials
	bucket     string
	httpClient *http.Client
	usePath    bool // 兼容 httptest 本地 IP / localhost 路径风格端点
}

// NewOSSClient 构建轻量 OSS V1 客户端；自动识别 localhost/IP 使用路径风格以便 httptest 联调。
func NewOSSClient(cred OSSCredentials, bucket string, hc *http.Client) *OSSClient {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Minute}
	}
	usePath := false
	if u, err := url.Parse(normalizeOSSEndpoint(cred.Endpoint)); err == nil {
		host := u.Hostname()
		if host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.Contains(host, ":") {
			usePath = true
		}
	}
	return &OSSClient{
		cred:       cred,
		bucket:     bucket,
		httpClient: hc,
		usePath:    usePath,
	}
}

func normalizeOSSEndpoint(ep string) string {
	ep = strings.TrimSpace(ep)
	if ep == "" {
		return "https://oss-cn-shenzhen.aliyuncs.com"
	}
	if !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
		ep = "https://" + ep
	}
	return strings.TrimRight(ep, "/")
}

func (c *OSSClient) buildURL(objectKey string, query url.Values) (string, error) {
	u, err := url.Parse(normalizeOSSEndpoint(c.cred.Endpoint))
	if err != nil {
		return "", err
	}
	escapedObj := escapeOSSObjectKey(objectKey)
	if c.usePath {
		u.Path = "/" + c.bucket + "/" + escapedObj
		u.RawPath = "/" + c.bucket + "/" + escapedObj
	} else {
		u.Host = c.bucket + "." + u.Host
		u.Path = "/" + escapedObj
		u.RawPath = "/" + escapedObj
	}
	if len(query) > 0 {
		u.RawQuery = encodeOSSQuery(query)
	}
	return u.String(), nil
}

func escapeOSSObjectKey(key string) string {
	key = strings.TrimPrefix(key, "/")
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func encodeOSSQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		vals := q[k]
		if len(vals) == 0 {
			if i > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(k))
			continue
		}
		for j, v := range vals {
			if i > 0 || j > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(k))
			if v != "" {
				b.WriteByte('=')
				b.WriteString(url.QueryEscape(v))
			}
		}
	}
	return b.String()
}

var ossSubresources = map[string]bool{
	"acl": true, "uploads": true, "location": true, "cors": true, "logging": true,
	"website": true, "referer": true, "lifecycle": true, "delete": true, "append": true,
	"tagging": true, "objectMeta": true, "uploadId": true, "partNumber": true,
	"security-token": true, "position": true, "img": true, "style": true, "styleName": true,
	"replication": true, "replicationProgress": true, "replicationLocation": true,
	"cname": true, "bucketInfo": true, "comp": true, "qos": true, "live": true,
	"status": true, "vod": true, "startTime": true, "endTime": true, "symlink": true,
	"x-oss-process": true, "response-content-type": true, "response-content-language": true,
	"response-expires": true, "response-cache-control": true, "response-content-disposition": true,
	"response-content-encoding": true, "sequential": true, "callback": true, "callback-var": true,
}

// signV1 按阿里云 OSS V1 规范计算 Authorization: OSS <AK>:<Base64(HMAC-SHA1)>。
func (c *OSSClient) signV1(req *http.Request, objectKey string, query url.Values) {
	if req.Header.Get("Date") == "" {
		req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	}
	if c.cred.SecurityToken != "" {
		req.Header.Set("x-oss-security-token", c.cred.SecurityToken)
	}

	contentMD5 := req.Header.Get("Content-MD5")
	contentType := req.Header.Get("Content-Type")
	date := req.Header.Get("Date")

	// CanonicalizedOSSHeaders：所有 x-oss-* 头小写排序合并
	ossHeaderMap := make(map[string][]string)
	for k, vals := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-oss-") {
			for _, v := range vals {
				ossHeaderMap[lk] = append(ossHeaderMap[lk], strings.TrimSpace(v))
			}
		}
	}
	ossKeys := make([]string, 0, len(ossHeaderMap))
	for k := range ossHeaderMap {
		ossKeys = append(ossKeys, k)
	}
	sort.Strings(ossKeys)
	var canonHeaders strings.Builder
	for _, k := range ossKeys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.Join(ossHeaderMap[k], ","))
		canonHeaders.WriteByte('\n')
	}

	// CanonicalizedResource
	resource := "/" + c.bucket + "/" + strings.TrimPrefix(objectKey, "/")
	if len(query) > 0 {
		var subKeys []string
		for k := range query {
			if ossSubresources[k] {
				subKeys = append(subKeys, k)
			}
		}
		sort.Strings(subKeys)
		if len(subKeys) > 0 {
			var sb strings.Builder
			sb.WriteString(resource)
			sb.WriteByte('?')
			for i, k := range subKeys {
				if i > 0 {
					sb.WriteByte('&')
				}
				sb.WriteString(k)
				if v := query.Get(k); v != "" {
					sb.WriteByte('=')
					sb.WriteString(v)
				}
			}
			resource = sb.String()
		}
	}

	stringToSign := req.Method + "\n" +
		contentMD5 + "\n" +
		contentType + "\n" +
		date + "\n" +
		canonHeaders.String() +
		resource

	mac := hmac.New(sha1.New, []byte(c.cred.AccessKeySecret))
	_, _ = mac.Write([]byte(stringToSign))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	req.Header.Set("Authorization", "OSS "+c.cred.AccessKeyID+":"+sig)
}

func (c *OSSClient) doRequest(ctx context.Context, method, objectKey string, query url.Values, headers map[string]string, body io.Reader, contentLength int64) (*http.Response, []byte, error) {
	reqURL, err := c.buildURL(objectKey, query)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return nil, nil, err
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.signV1(req, objectKey, query)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		ossErr := &OSSError{Status: resp.StatusCode}
		if xml.Unmarshal(data, ossErr) != nil || ossErr.Code == "" {
			ossErr.Message = strings.TrimSpace(string(data))
		}
		return resp, data, ossErr
	}
	return resp, data, nil
}

// PutObject 执行单次对象上传（如 0 字节文件）并透传 115 callback 头，返回回调 JSON 原文。
func (c *OSSClient) PutObject(ctx context.Context, objectKey string, data []byte, headers map[string]string) ([]byte, error) {
	_, body, err := c.doRequest(ctx, http.MethodPut, objectKey, nil, headers, bytes.NewReader(data), int64(len(data)))
	return body, err
}

type initiateMultipartResult struct {
	UploadID string `xml:"UploadId"`
}

// InitiateMultipartUpload 初始化 OSS 分片上传会话（带 encoding-type=url&sequential=）。
func (c *OSSClient) InitiateMultipartUpload(ctx context.Context, objectKey string) (string, error) {
	q := url.Values{}
	q.Set("uploads", "")
	q.Set("encoding-type", "url")
	q.Set("sequential", "")
	_, body, err := c.doRequest(ctx, http.MethodPost, objectKey, q, nil, nil, 0)
	if err != nil {
		return "", err
	}
	var res initiateMultipartResult
	if err := xml.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("oss init multipart 解析失败: %w", err)
	}
	if res.UploadID == "" {
		return "", errors.New("oss init multipart 未返回 UploadId")
	}
	return res.UploadID, nil
}

// UploadPart 上传单个分片并返回 ETag。
func (c *OSSClient) UploadPart(ctx context.Context, objectKey, uploadID string, partNumber int, body io.Reader, size int64) (string, error) {
	q := url.Values{}
	q.Set("partNumber", strconv.Itoa(partNumber))
	q.Set("uploadId", uploadID)
	resp, _, err := c.doRequest(ctx, http.MethodPut, objectKey, q, nil, body, size)
	if err != nil {
		return "", err
	}
	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if etag == "" {
		return "", fmt.Errorf("oss upload part %d 响应缺少 ETag", partNumber)
	}
	return etag, nil
}

type listPartsResult struct {
	IsTruncated          bool      `xml:"IsTruncated"`
	NextPartNumberMarker string    `xml:"NextPartNumberMarker"`
	Parts                []OSSPart `xml:"Part"`
}

// ListParts 分页拉取指定 uploadId 在 OSS 端已权威确认的全部分片。
func (c *OSSClient) ListParts(ctx context.Context, objectKey, uploadID string) ([]OSSPart, error) {
	var all []OSSPart
	marker := ""
	for {
		q := url.Values{}
		q.Set("uploadId", uploadID)
		if marker != "" {
			q.Set("part-number-marker", marker)
		}
		_, body, err := c.doRequest(ctx, http.MethodGet, objectKey, q, nil, nil, 0)
		if err != nil {
			return nil, err
		}
		var res listPartsResult
		if err := xml.Unmarshal(body, &res); err != nil {
			return nil, fmt.Errorf("oss list parts 解析失败: %w", err)
		}
		all = append(all, res.Parts...)
		if !res.IsTruncated {
			break
		}
		if res.NextPartNumberMarker == "" || res.NextPartNumberMarker == marker {
			break
		}
		marker = res.NextPartNumberMarker
	}
	return all, nil
}

type completePartXML struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeMultipartXML struct {
	XMLName xml.Name          `xml:"CompleteMultipartUpload"`
	Parts   []completePartXML `xml:"Part"`
}

// CompleteMultipartUpload 合并已上传全部分片并透传 115 callback 头，返回回调 JSON 正文。
func (c *OSSClient) CompleteMultipartUpload(ctx context.Context, objectKey, uploadID string, parts []OSSPart, headers map[string]string) ([]byte, error) {
	payload := completeMultipartXML{Parts: make([]completePartXML, 0, len(parts))}
	for _, p := range parts {
		payload.Parts = append(payload.Parts, completePartXML{
			PartNumber: p.PartNumber,
			ETag:       p.ETag,
		})
	}
	xmlBytes, err := xml.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reqHeaders := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		reqHeaders[k] = v
	}
	reqHeaders["Content-Type"] = "application/xml"

	q := url.Values{}
	q.Set("uploadId", uploadID)
	_, body, err := c.doRequest(ctx, http.MethodPost, objectKey, q, reqHeaders, bytes.NewReader(xmlBytes), int64(len(xmlBytes)))
	return body, err
}

// AbortMultipartUpload 中止并清理失效的 OSS 分片上传会话。
func (c *OSSClient) AbortMultipartUpload(ctx context.Context, objectKey, uploadID string) error {
	q := url.Values{}
	q.Set("uploadId", uploadID)
	_, _, err := c.doRequest(ctx, http.MethodDelete, objectKey, q, nil, nil, 0)
	return err
}

func encodeOSSCallbackHeader(raw string) string {
	return base64.StdEncoding.EncodeToString([]byte(raw))
}
