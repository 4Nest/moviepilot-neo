package pluginsdk

// RegistrySchemaVersion 标识去中心化插件源索引 registry.json 的当前格式版本。
const RegistrySchemaVersion = 1

// RegistryIndex 对应去中心化插件源的 registry.json 索引文件（可附 registry.json.sig ed25519 签名）。
type RegistryIndex struct {
	SchemaVersion      int                 `json:"schema_version"`
	Name               string              `json:"name"`
	Description        string              `json:"description,omitempty"`
	UpdatedAt          string              `json:"updated_at,omitempty"`
	VerifiedPublishers []VerifiedPublisher `json:"verified_publishers,omitempty"`
	Plugins            []RegistryPlugin    `json:"plugins"`
}

// VerifiedPublisher 由官方源签名下发的认证作者条目（映射作者源 URL 与其 ed25519 公钥）。
type VerifiedPublisher struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	RegistryURL string `json:"registry_url"`
	PublicKey   string `json:"public_key"` // hex 编码的 32 字节 ed25519 公钥
}

// RegistryPlugin 描述源索引中的单个插件发布版本。
type RegistryPlugin struct {
	ID             string                      `json:"id"`
	Name           string                      `json:"name"`
	Version        string                      `json:"version"`
	APIVersion     int                         `json:"api_version"`
	Runtime        string                      `json:"runtime,omitempty"`
	Description    string                      `json:"description,omitempty"`
	Author         string                      `json:"author,omitempty"`
	AuthorURL      string                      `json:"author_url,omitempty"`
	Icon           string                      `json:"icon,omitempty"`
	Label          string                      `json:"label,omitempty"`
	MinCoreVersion string                      `json:"min_core_version,omitempty"`
	MaxCoreVersion string                      `json:"max_core_version,omitempty"`
	Permissions    []string                    `json:"permissions,omitempty"`
	Requires       RequiresSpec                `json:"requires,omitempty"`
	Artifacts      map[string]RegistryArtifact `json:"artifacts"` // key: "linux/amd64" | "linux/arm64" | "linux/arm/v7" | "darwin/arm64"
}

// RegistryArtifact 描述某个平台架构对应的构建产物压缩包（.tar.gz / .zip）及其校验摘要。
type RegistryArtifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size,omitempty"`
}
