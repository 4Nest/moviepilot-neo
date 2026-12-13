package indexer

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const maxRSSBodyBytes = 8 * 1024 * 1024

type rssConditionalEntry struct {
	etag         string
	lastModified string
	items        []domain.TorrentInfo
}

var (
	rssCondMu    sync.RWMutex
	rssCondCache = make(map[string]rssConditionalEntry)
)

// FetchSiteRSS 拉取并解析单个站点的 RSS/Atom 订阅源（自动携带站点 Cookie/UA/Referer，防御 HTML 登录页误解析）。
func FetchSiteRSS(ctx context.Context, client *http.Client, site *ResolvedSite) ([]domain.TorrentInfo, error) {
	if site == nil {
		return nil, fmt.Errorf("站点为空")
	}
	rssURL := strings.TrimSpace(site.Runtime.RSS)
	if rssURL == "" {
		return nil, nil
	}
	lowerURL := strings.ToLower(rssURL)
	if !strings.HasPrefix(lowerURL, "http://") && !strings.HasPrefix(lowerURL, "https://") {
		return nil, fmt.Errorf("站点 %s RSS 地址配置无效(%q)，请在站点编辑中填写完整 http(s):// RSS 链接或清空", site.Runtime.Name, rssURL)
	}
	if parsedURL, perr := url.Parse(rssURL); perr != nil || strings.TrimSpace(parsedURL.Host) == "" {
		return nil, fmt.Errorf("站点 %s RSS 地址配置无效(%q)，请在站点编辑中填写完整 http(s):// RSS 链接或清空", site.Runtime.Name, rssURL)
	}
	if client == nil {
		timeout := time.Duration(site.Runtime.Timeout) * time.Second
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		client = &http.Client{Timeout: timeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rssURL, nil)
	if err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(site.Runtime.UA)
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.8")
	if cookie := strings.TrimSpace(site.Runtime.Cookie); cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if ref := strings.TrimSpace(site.Runtime.URL); ref != "" {
		req.Header.Set("Referer", ref)
	}
	// 条件请求（ETag / Last-Modified）：服务端返回 304 Not Modified 时零解析直接复用缓存，消除无新种时的全量 XML/词法解析
	rssCondMu.RLock()
	condEnt, hasCond := rssCondCache[rssURL]
	rssCondMu.RUnlock()
	if hasCond {
		if condEnt.etag != "" {
			req.Header.Set("If-None-Match", condEnt.etag)
		}
		if condEnt.lastModified != "" {
			req.Header.Set("If-Modified-Since", condEnt.lastModified)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && hasCond {
		cp := make([]domain.TorrentInfo, len(condEnt.items))
		copy(cp, condEnt.items)
		return cp, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("站点 %s RSS 返回 HTTP %d", site.Runtime.Name, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRSSBodyBytes))
	if err != nil {
		return nil, err
	}
	headLen := len(body)
	if headLen > 512 {
		headLen = 512
	}
	headLower := strings.ToLower(string(bytes.TrimSpace(body[:headLen])))
	if (strings.HasPrefix(headLower, "<!doctype html") || strings.HasPrefix(headLower, "<html")) &&
		!strings.Contains(headLower, "<rss") && !strings.Contains(headLower, "<feed") {
		return nil, fmt.Errorf("站点 %s RSS 返回 HTML 页面（可能未登录或 RSS 链接误填）", site.Runtime.Name)
	}
	items, perr := ParseRSSStreamWithURL(bytes.NewReader(body), site, rssURL)
	if perr == nil {
		etag := strings.TrimSpace(resp.Header.Get("ETag"))
		lm := strings.TrimSpace(resp.Header.Get("Last-Modified"))
		if etag != "" || lm != "" {
			cp := make([]domain.TorrentInfo, len(items))
			copy(cp, items)
			rssCondMu.Lock()
			if len(rssCondCache) > 256 {
				clear(rssCondCache)
			}
			rssCondCache[rssURL] = rssConditionalEntry{etag: etag, lastModified: lm, items: cp}
			rssCondMu.Unlock()
		}
	}
	return items, perr
}

// ParseRSSStream 流式解析 RSS 2.0 与 Atom 源，严格锁定条目直接子元素深度（depth == 2），
// 防止嵌套 <source><title> 或 <media:group><title> 污染主标题与链接，并按站点 RSS URL 开关执行标题/简介/标签/时间规范化。
func ParseRSSStream(r io.Reader, site *ResolvedSite) ([]domain.TorrentInfo, error) {
	rssURL := ""
	if site != nil {
		rssURL = strings.TrimSpace(site.Runtime.RSS)
	}
	return ParseRSSStreamWithURL(r, site, rssURL)
}

// ParseRSSStreamWithURL 流式解析 RSS 2.0 与 Atom 源，并结合传入 rssURL 查询参数规范化标题、简介、标签、体积与发布时间。
func ParseRSSStreamWithURL(r io.Reader, site *ResolvedSite, rssURL string) ([]domain.TorrentInfo, error) {
	flags := parseRSSURLFlags(rssURL)
	if site != nil && !flags.isTTG {
		dom := strings.ToLower(strings.TrimSpace(site.Runtime.Domain))
		if dom == "" {
			dom = strings.ToLower(strings.TrimSpace(site.Def.Domain))
		}
		if strings.Contains(dom, "totheglory") {
			flags.isTTG = true
		}
	}
	dec := xml.NewDecoder(r)
	dec.Strict = false

	var (
		items          []domain.TorrentInfo
		inItem         bool
		itemDepth      int // 相对当前 <item>/<entry> 的嵌套深度：item 自身为 1，直接子元素为 2，嵌套子元素（如 <source>/<torrent>）>= 3
		currentTag     string
		currentParent  string
		tagStack       []string
		cur            domain.TorrentInfo
		textBuf        strings.Builder
	)

	resetItem := func() {
		if site != nil {
			cur = baseTorrentMeta(site)
		} else {
			cur = domain.TorrentInfo{
				DownloadVolumeFactor: 1.0,
				UploadVolumeFactor:   1.0,
				Freeleech:            "普通",
			}
		}
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return items, err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if !inItem && (local == "item" || local == "entry") {
				inItem = true
				itemDepth = 1
				tagStack = []string{local}
				resetItem()
				continue
			}
			if !inItem {
				continue
			}

			itemDepth++
			if len(tagStack) > 0 {
				currentParent = tagStack[len(tagStack)-1]
			}
			tagStack = append(tagStack, local)
			currentTag = local
			textBuf.Reset()

			// 仅在直接子元素（depth == 2）处理 <enclosure> 与 Atom <link href="..."/>
			if itemDepth == 2 {
				switch local {
				case "enclosure":
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "url":
							if cur.Enclosure == "" {
								cur.Enclosure = strings.TrimSpace(attr.Value)
							}
						case "length":
							if sz := jsonInt64(attr.Value); sz > 0 && cur.Size == 0 {
								cur.Size = sz
							}
						}
					}
				case "link":
					var href, rel, typ string
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "href":
							href = strings.TrimSpace(attr.Value)
						case "rel":
							rel = strings.ToLower(strings.TrimSpace(attr.Value))
						case "type":
							typ = strings.ToLower(strings.TrimSpace(attr.Value))
						}
					}
					if href != "" {
						if rel == "enclosure" || strings.Contains(typ, "bittorrent") || strings.HasPrefix(href, "magnet:") {
							if cur.Enclosure == "" {
								cur.Enclosure = href
							}
						} else if cur.PageURL == "" {
							cur.PageURL = href
						}
					}
				case "attr":
					// 支持 Torznab / Newznab <torznab:attr name="..." value="..."/> 属性键值对
					var attrName, attrVal string
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "name":
							attrName = strings.ToLower(strings.TrimSpace(attr.Value))
						case "value":
							attrVal = strings.TrimSpace(attr.Value)
						}
					}
					applyTorznabAttr(&cur, attrName, attrVal)
				}
			}

		case xml.CharData:
			if inItem {
				textBuf.Write(t)
			}

		case xml.EndElement:
			if !inItem {
				continue
			}
			local := strings.ToLower(t.Name.Local)
			val := strings.TrimSpace(textBuf.String())

			if itemDepth == 2 && local == currentTag {
				// 严格只在 depth == 2 捕获条目级核心字段，免疫 <source><title> 等深层嵌套污染
				switch local {
				case "title":
					if cur.Title == "" && val != "" {
						cur.Title = val
					}
				case "description", "summary":
					if cur.Description == "" && val != "" {
						cur.Description = val
					}
				case "link":
					if val != "" {
						if strings.HasPrefix(val, "magnet:") || strings.HasSuffix(strings.ToLower(val), ".torrent") {
							if cur.Enclosure == "" {
								cur.Enclosure = val
							}
						} else if cur.PageURL == "" {
							cur.PageURL = val
						}
					}
				case "pubdate", "published", "updated":
					if cur.PubDate == "" && val != "" {
						cur.PubDate = val
					}
				case "seeders":
					cur.Seeders = parseFirstInt(val)
				case "leechers":
					cur.Peers = parseFirstInt(val)
				case "downloads":
					cur.Grabs = parseFirstInt(val)
				case "size":
					if cur.Size == 0 {
						cur.Size = ParseFileSizeBytes(val)
					}
				case "infohash":
					if cur.InfoHash == "" && val != "" {
						cur.InfoHash = strings.ToLower(val)
					}
				case "category":
					if cur.Category == "" && val != "" {
						cur.Category = val
					}
				case "promotion_until":
					if cur.FreeDate == "" && val != "" && !strings.HasPrefix(val, "0000-00-00") {
						cur.FreeDate = val
					}
				// AniBT 官方 RSS 命名空间字段 (<anibt:torrentUrl>, <anibt:fileSize>, <anibt:animeTitle>, ...)
				case "torrenturl":
					if val != "" && (cur.Enclosure == "" || strings.HasPrefix(val, "magnet:")) {
						cur.Enclosure = val
					}
				case "releasepageurl":
					if val != "" {
						cur.PageURL = val
					}
				case "filesize":
					if cur.Size == 0 {
						if sz := jsonInt64(val); sz > 0 {
							cur.Size = sz
						} else {
							cur.Size = ParseFileSizeBytes(val)
						}
					}
				case "animetitle":
					if cur.Description == "" && val != "" {
						cur.Description = val
					}
				case "groupname", "resolution", "subtitle", "language", "format", "customtag":
					if val != "" {
						cur.Labels = appendUniqueLabel(cur.Labels, val)
					}
				}
			} else if itemDepth == 3 && currentParent == "torrent" {
				// Mikan / 常见 RSS 扩展 <torrent><contentLength> / <pubDate>
				switch local {
				case "contentlength":
					if sz := jsonInt64(val); sz > 0 && cur.Size == 0 {
						cur.Size = sz
					}
				case "pubdate":
					if cur.PubDate == "" && val != "" {
						cur.PubDate = val
					}
				}
			}

			textBuf.Reset()
			itemDepth--
			if len(tagStack) > 0 {
				tagStack = tagStack[:len(tagStack)-1]
			}
			if itemDepth <= 0 {
				inItem = false
				if cur.Title != "" {
					if cur.Enclosure == "" && cur.PageURL != "" && strings.HasPrefix(cur.PageURL, "magnet:") {
						cur.Enclosure = cur.PageURL
					}
					normalizeRSSItem(&cur, flags)
					if cur.Title != "" {
						items = append(items, cur)
					}
				}
			}
		}
	}
	return items, nil
}

// RSSItemFingerprint 计算 RSS 条目去重指纹（用于增量直推与工作流 only_new）。
func RSSItemFingerprint(t domain.TorrentInfo) string {
	raw := strings.ToLower(strings.TrimSpace(t.InfoHash))
	if raw == "" {
		raw = strings.TrimSpace(t.Enclosure) + "|" + strings.TrimSpace(t.PageURL) + "|" + strings.TrimSpace(t.Title)
	}
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func appendUniqueLabel(xs []string, val string) []string {
	for _, x := range xs {
		if strings.EqualFold(x, val) {
			return xs
		}
	}
	return append(xs, val)
}

func applyTorznabAttr(cur *domain.TorrentInfo, name, val string) {
	if cur == nil || name == "" || val == "" {
		return
	}
	switch name {
	case "seeders":
		cur.Seeders = parseFirstInt(val)
	case "peers", "leechers":
		cur.Peers = parseFirstInt(val)
	case "grabs", "downloads":
		cur.Grabs = parseFirstInt(val)
	case "size":
		if sz := jsonInt64(val); sz > 0 && cur.Size == 0 {
			cur.Size = sz
		} else if cur.Size == 0 {
			cur.Size = ParseFileSizeBytes(val)
		}
	case "infohash":
		if cur.InfoHash == "" {
			cur.InfoHash = strings.ToLower(val)
		}
	case "magneturl":
		if cur.Enclosure == "" || strings.HasPrefix(strings.ToLower(val), "magnet:") {
			cur.Enclosure = val
		}
	case "downloadvolumefactor":
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			cur.DownloadVolumeFactor = f
			switch {
			case f <= 0:
				cur.Freeleech = "免费"
			case f <= 0.35:
				cur.Freeleech = "30%"
			case f <= 0.55:
				cur.Freeleech = "50%"
			default:
				cur.Freeleech = "普通"
			}
		}
	case "uploadvolumefactor":
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			cur.UploadVolumeFactor = f
		}
	case "imdb", "imdbid":
		if cur.IMDBID == "" {
			v := strings.TrimSpace(val)
			if !strings.HasPrefix(strings.ToLower(v), "tt") {
				v = "tt" + v
			}
			cur.IMDBID = v
		}
	case "category":
		if cur.Category == "" {
			cur.Category = val
		}
	}
}
