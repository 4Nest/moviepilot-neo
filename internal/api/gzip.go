package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

const gzipMinBytes = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// gzipResponseWriter 缓冲小响应以决定是否启用 gzip 压缩，同时自动跳过 SSE、二进制流、Range 请求与已压缩响应。
type gzipResponseWriter struct {
	http.ResponseWriter
	buf         bytes.Buffer
	statusCode  int
	wroteHeader bool
	decided     bool
	useGzip     bool
	gz          *gzip.Writer
}

func isCompressibleContentType(ct string) bool {
	if ct == "" {
		return true
	}
	low := strings.ToLower(ct)
	if strings.Contains(low, "text/event-stream") ||
		strings.Contains(low, "image/") ||
		strings.Contains(low, "video/") ||
		strings.Contains(low, "audio/") ||
		strings.Contains(low, "application/octet-stream") ||
		strings.Contains(low, "application/zip") ||
		strings.Contains(low, "application/gzip") ||
		strings.Contains(low, "application/x-bittorrent") {
		return false
	}
	return strings.Contains(low, "application/json") ||
		strings.Contains(low, "text/") ||
		strings.Contains(low, "javascript") ||
		strings.Contains(low, "xml") ||
		strings.Contains(low, "svg")
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.statusCode = code
	g.wroteHeader = true
	// 对于 SSE 或非可压缩内容，立刻直通写头以支持流式推送
	ct := g.Header().Get("Content-Type")
	ce := g.Header().Get("Content-Encoding")
	if ce != "" || code == http.StatusNoContent || code == http.StatusNotModified || !isCompressibleContentType(ct) {
		g.decided = true
		g.useGzip = false
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.statusCode = http.StatusOK
		g.wroteHeader = true
	}
	if !g.decided {
		ct := g.Header().Get("Content-Type")
		ce := g.Header().Get("Content-Encoding")
		if ce != "" || g.statusCode == http.StatusNoContent || g.statusCode == http.StatusNotModified || !isCompressibleContentType(ct) {
			g.decided = true
			g.useGzip = false
			g.ResponseWriter.WriteHeader(g.statusCode)
			if g.buf.Len() > 0 {
				_, _ = g.ResponseWriter.Write(g.buf.Bytes())
				g.buf.Reset()
			}
			return g.ResponseWriter.Write(p)
		}
		if g.buf.Len()+len(p) >= gzipMinBytes {
			g.decided = true
			g.useGzip = true
			g.Header().Del("Content-Length")
			g.Header().Set("Content-Encoding", "gzip")
			g.Header().Add("Vary", "Accept-Encoding")
			g.ResponseWriter.WriteHeader(g.statusCode)
			gz := gzipWriterPool.Get().(*gzip.Writer)
			gz.Reset(g.ResponseWriter)
			g.gz = gz
			if g.buf.Len() > 0 {
				if _, err := g.gz.Write(g.buf.Bytes()); err != nil {
					return 0, err
				}
				g.buf.Reset()
			}
			return g.gz.Write(p)
		}
		return g.buf.Write(p)
	}
	if g.useGzip && g.gz != nil {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if !g.decided {
		g.decided = true
		g.useGzip = false
		if !g.wroteHeader {
			g.statusCode = http.StatusOK
			g.wroteHeader = true
		}
		g.ResponseWriter.WriteHeader(g.statusCode)
		if g.buf.Len() > 0 {
			_, _ = g.ResponseWriter.Write(g.buf.Bytes())
			g.buf.Reset()
		}
	}
	if g.useGzip && g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := g.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (g *gzipResponseWriter) close() {
	if g.useGzip && g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
		return
	}
	if !g.decided && g.wroteHeader {
		g.decided = true
		g.ResponseWriter.WriteHeader(g.statusCode)
		if g.buf.Len() > 0 {
			_, _ = g.ResponseWriter.Write(g.buf.Bytes())
			g.buf.Reset()
		}
	}
}

// gzipMiddleware 对大于 1KB 的 JSON/文本响应透明启用 gzip 压缩（自动跳过 SSE、WebSocket、Range 与媒体流端点）。
func (s *Server) gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead ||
			!strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") ||
			strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") ||
			r.Header.Get("Upgrade") != "" ||
			r.Header.Get("Range") != "" ||
			strings.HasPrefix(r.URL.Path, "/api/v1/logging/stream") ||
			strings.HasPrefix(r.URL.Path, "/api/v1/warp/") ||
			strings.HasPrefix(r.URL.Path, "/api/v1/system/cache/image") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}
