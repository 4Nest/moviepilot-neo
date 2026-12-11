// mp-corpus 是 NeoLex v2 与三层过滤引擎的 58,000+ 真实语料压测实验室与 TSLM 训练集导出工具。
// 用法：
//   mp-corpus bench [--corpus-dir testdata/corpus] [--top 20] [--fail-on-gate]
//   mp-corpus export-tslm [--corpus-dir testdata/corpus] [--out /tmp/tslm_train.jsonl] [--limit 5000]
//   mp-corpus filter-bench [--corpus-dir testdata/corpus]
package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type goldenRecord struct {
	ID             string         `json:"id"`
	Source         string         `json:"source"`
	Category       string         `json:"category"`
	Transformation string         `json:"transformation"`
	Title          string         `json:"title"`
	Subtitle       string         `json:"subtitle"`
	Entrypoint     string         `json:"entrypoint"`
	Expected       map[string]any `json:"expected"`
}

type archiveRecord struct {
	SiteFamily string   `json:"site_family"`
	Category   string   `json:"category"`
	Title      string   `json:"title"`
	Subtitle   string   `json:"subtitle"`
	Labels     []string `json:"labels"`
	SizeBytes  int64    `json:"size_bytes"`
	Promo      string   `json:"promo"`
	IsArchive  bool     `json:"is_archive"`
}

type metaCaseRecord struct {
	Title      string         `json:"title"`
	Path       string         `json:"path"`
	Subtitle   string         `json:"subtitle"`
	Target     map[string]any `json:"target"`
	RustTarget map[string]any `json:"rust_target"`
}

type groupCaseBlock struct {
	Domain string `json:"domain"`
	Groups []struct {
		Title string `json:"title"`
		Group string `json:"group"`
	} `json:"groups"`
}

type failCluster struct {
	Key      string
	Count    int
	Examples []string
}

type datasetStats struct {
	Name            string
	Records         int
	RecordPassed    int
	Assertions      int
	AssertionPassed int
	Elapsed         time.Duration
	Clusters        map[string]*failCluster
}

func main() {
	if len(os.Args) < 2 {
		runBench(nil)
		return
	}
	sub := os.Args[1]
	switch sub {
	case "bench":
		runBench(os.Args[2:])
	case "export-tslm":
		runExportTSLM(os.Args[2:])
	case "filter-bench":
		runFilterBench(os.Args[2:])
	default:
		if strings.HasPrefix(sub, "-") {
			runBench(os.Args[1:])
			return
		}
		fmt.Fprintf(os.Stderr, "未知子命令: %s (支持 bench | export-tslm | filter-bench)\n", sub)
		os.Exit(2)
	}
}

func runBench(args []string) {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	corpusDir := fs.String("corpus-dir", "testdata/corpus", "语料目录")
	topN := fs.Int("top", 25, "显示前 N 个误差聚类")
	failGate := fs.Bool("fail-on-gate", false, "未达强制验收门禁时返回非零退出码")
	minThroughput := fs.Float64("min-throughput", 80000, "纯词法单核吞吐门禁（条/秒）")
	groupSeed := fs.Bool("group-seed", false, "按原始种子 ID 聚类误差（快速定位全量唯一根因）")
	cpuProf := fs.String("cpuprofile", "", "将 CPU 性能剖析写入指定文件路径")
	_ = fs.Parse(args)
	groupBySeedFlag = *groupSeed

	if *cpuProf != "" {
		pf, err := os.Create(*cpuProf)
		if err != nil {
			fmt.Fprintf(os.Stderr, "创建 cpuprofile 失败: %v\n", err)
			os.Exit(2)
		}
		defer pf.Close()
		if err := pprof.StartCPUProfile(pf); err != nil {
			fmt.Fprintf(os.Stderr, "启动 cpuprofile 失败: %v\n", err)
			os.Exit(2)
		}
		defer pprof.StopCPUProfile()
	}

	fmt.Printf("=== NeoLex v2 全量 58,000+ 语料压测基准 (%s) ===\n", *corpusDir)

	btStats := evalGoldenGzip(filepath.Join(*corpusDir, "bt_pt_10k.jsonl.gz"), "bt_pt_10k")
	subStats := evalGoldenGzip(filepath.Join(*corpusDir, "subtitle_10k.jsonl.gz"), "subtitle_10k")
	metaStats := evalMetaCases(filepath.Join(*corpusDir, "meta_cases.json"))
	grpStats := evalGroupCases(filepath.Join(*corpusDir, "groups_cases.json"))
	archTotal, archOK, badYears, archElapsed, archFails := evalArchivePaths(filepath.Join(*corpusDir, "archive_paths.jsonl"))
	edgeTotal, edgeBadYears, edgeElapsed := evalEdgeCorpus(*corpusDir)

	// 纯词法单核吞吐压测（以全部已加载的 58,000+ 条真实样本实际单核连续解析计时）
	throughputSamples := btStats.Records + subStats.Records + archTotal + edgeTotal
	totalElapsed := btStats.Elapsed + subStats.Elapsed + archElapsed + edgeElapsed
	throughput := float64(throughputSamples) / totalElapsed.Seconds()

	// 百条自定义正则词表压测（要求 < 100µs/条）
	hundredWordsUS := benchHundredCustomRules(filepath.Join(*corpusDir, "subtitle_10k.jsonl.gz"))

	printDatasetReport(btStats, *topN)
	printDatasetReport(subStats, *topN)
	printDatasetReport(metaStats, *topN)
	printDatasetReport(grpStats, *topN)

	archRate := 0.0
	if archTotal > 0 {
		archRate = float64(archOK) * 100.0 / float64(archTotal)
	}
	fmt.Printf("\n[archive_paths] total=%d idempotent=%d (%.4f%%) bad_years=%d elapsed=%v\n",
		archTotal, archOK, archRate, badYears, archElapsed.Round(time.Millisecond))
	for i, f := range archFails {
		if i >= 10 {
			break
		}
		fmt.Printf("  archive fail: %s\n", f)
	}

	fmt.Printf("[site_rss+bt_edge] total=%d bad_years=%d elapsed=%v\n",
		edgeTotal, edgeBadYears, edgeElapsed.Round(time.Millisecond))

	fmt.Printf("\n=== 综合性能与验收门禁 ===\n")
	fmt.Printf("总样本量: %d 条 | 总耗时: %v | 纯词法单核吞吐: %.0f 条/秒 (门禁 >= %.0f 条/秒)\n",
		throughputSamples, totalElapsed.Round(time.Millisecond), throughput, *minThroughput)
	fmt.Printf("挂载 100 条自定义正则词表平均耗时: %.2f µs/条 (门禁 < 100 µs/条)\n", hundredWordsUS)
	fmt.Printf("bt_pt_10k 断言: %d/%d (%.4f%%) | 记录: %d/%d (%.2f%%)\n",
		btStats.AssertionPassed, btStats.Assertions, pct(btStats.AssertionPassed, btStats.Assertions),
		btStats.RecordPassed, btStats.Records, pct(btStats.RecordPassed, btStats.Records))
	fmt.Printf("subtitle_10k 断言: %d/%d (%.4f%%) | 记录: %d/%d (%.2f%%)\n",
		subStats.AssertionPassed, subStats.Assertions, pct(subStats.AssertionPassed, subStats.Assertions),
		subStats.RecordPassed, subStats.Records, pct(subStats.RecordPassed, subStats.Records))
	fmt.Printf("archive 幂等: %.4f%% (门禁 >= 99.98%%) | 总 BadYear: %d (门禁 = 0)\n",
		archRate, badYears+edgeBadYears)

	gateOK := btStats.AssertionPassed == btStats.Assertions &&
		subStats.AssertionPassed == subStats.Assertions &&
		archRate >= 99.98 &&
		badYears == 0 &&
		edgeBadYears == 0 &&
		throughput >= *minThroughput &&
		hundredWordsUS < 100

	if gateOK {
		fmt.Println("GATE: PASS")
	} else {
		fmt.Println("GATE: FAIL")
		if *failGate {
			os.Exit(1)
		}
	}
}

var groupBySeedFlag bool

func seedIDOf(recID string) string {
	id := strings.TrimPrefix(recID, "subtitle-")
	if idx := strings.Index(id, "--"); idx > 0 {
		id = id[:idx]
	}
	// 去除 description-isolation 末尾的 -0 / -1 / -2 序号
	if len(id) > 2 && id[len(id)-2] == '-' && id[len(id)-1] >= '0' && id[len(id)-1] <= '9' {
		id = id[:len(id)-2]
	}
	return id
}

func evalGoldenGzip(path, name string) datasetStats {
	st := datasetStats{Name: name, Clusters: make(map[string]*failCluster)}
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开 %s 失败: %v\n", path, err)
		return st
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		fmt.Fprintf(os.Stderr, "解压 %s 失败: %v\n", path, err)
		return st
	}
	defer gz.Close()

	// 先加载全部样本到内存，使计时准确反映纯解析吞吐（不含 gzip I/O）
	var records []goldenRecord
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec goldenRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		records = append(records, rec)
	}

	start := time.Now()
	parsedList := make([]*domain.ParsedMedia, len(records))
	for i, rec := range records {
		isFile := rec.Entrypoint == "path"
		parsedList[i] = metainfo.ParseWithOptions(rec.Title, rec.Subtitle, nil, isFile, metainfo.ParseOptions{})
	}
	st.Elapsed = time.Since(start)
	st.Records = len(records)

	for i, rec := range records {
		pm := parsedList[i]
		recOK := true
		for field, want := range rec.Expected {
			st.Assertions++
			got := extractFieldFromParsed(pm, field)
			if fieldEqual(field, got, want) {
				st.AssertionPassed++
			} else {
				recOK = false
				cat := rec.Category
				if cat == "" {
					cat = rec.Transformation
				}
				ckey := fmt.Sprintf("%s|%s|want=%v|got=%v", field, cat, fmtVal(want), fmtVal(got))
				if groupBySeedFlag {
					ckey = fmt.Sprintf("%s|%s|want=%v|got=%v", seedIDOf(rec.ID), field, fmtVal(want), fmtVal(got))
				}
				c, ok := st.Clusters[ckey]
				if !ok {
					c = &failCluster{Key: ckey}
					st.Clusters[ckey] = c
				}
				c.Count++
				if len(c.Examples) < 3 {
					c.Examples = append(c.Examples, fmt.Sprintf("[%s] title=%q sub=%q", rec.ID, rec.Title, rec.Subtitle))
				}
			}
		}
		if recOK {
			st.RecordPassed++
		}
	}
	return st
}

func extractFieldFromParsed(pm *domain.ParsedMedia, field string) any {
	switch field {
	case "cn_name":
		if pm.CNName == "" {
			return nil
		}
		return pm.CNName
	case "en_name":
		if pm.ENName == "" {
			return nil
		}
		return pm.ENName
	case "year":
		if pm.Year == "" {
			return nil
		}
		return pm.Year
	case "begin_season":
		if pm.BeginSeason == nil {
			return nil
		}
		return *pm.BeginSeason
	case "end_season":
		if pm.EndSeason == nil {
			return nil
		}
		return *pm.EndSeason
	case "total_season":
		return pm.TotalSeason
	case "begin_episode":
		if pm.BeginEpisode == nil {
			return nil
		}
		return *pm.BeginEpisode
	case "end_episode":
		if pm.EndEpisode == nil {
			return nil
		}
		return *pm.EndEpisode
	case "total_episode":
		return pm.TotalEpisode
	case "resource_pix":
		if pm.ResourcePix == "" {
			return nil
		}
		return pm.ResourcePix
	case "resource_type":
		if pm.ResourceType == "" {
			return nil
		}
		return pm.ResourceType
	case "resource_effect":
		if pm.ResourceEffect == "" {
			return nil
		}
		return pm.ResourceEffect
	case "video_encode":
		if pm.VideoEncode == "" {
			return nil
		}
		return pm.VideoEncode
	case "video_bit":
		if pm.VideoBit == "" {
			return nil
		}
		return pm.VideoBit
	case "fps":
		if pm.FPS == nil {
			return nil
		}
		return *pm.FPS
	case "type":
		return string(pm.Type)
	case "isfile":
		return pm.IsFile
	case "tmdbid":
		if pm.ExplicitTMDBID == nil {
			return nil
		}
		return *pm.ExplicitTMDBID
	default:
		return nil
	}
}

func fieldEqual(_ string, got, want any) bool {
	if want == nil {
		return got == nil
	}
	if got == nil {
		return false
	}
	switch w := want.(type) {
	case float64:
		switch g := got.(type) {
		case int:
			return float64(g) == w
		case float64:
			return g == w
		}
	case bool:
		g, ok := got.(bool)
		return ok && g == w
	case string:
		g, ok := got.(string)
		return ok && g == w
	}
	return fmt.Sprint(got) == fmt.Sprint(want)
}

func fmtVal(v any) string {
	if v == nil {
		return "null"
	}
	if f, ok := v.(float64); ok && f == float64(int(f)) {
		return strconv.Itoa(int(f))
	}
	return fmt.Sprintf("%v", v)
}

func evalMetaCases(path string) datasetStats {
	st := datasetStats{Name: "meta_cases", Clusters: make(map[string]*failCluster)}
	data, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	var cases []metaCaseRecord
	if err := json.Unmarshal(data, &cases); err != nil {
		return st
	}
	start := time.Now()
	st.Records = len(cases)
	for i, c := range cases {
		var pm *domain.ParsedMedia
		if c.Path != "" {
			pm = metainfo.ParsePath(c.Path)
		} else {
			pm = metainfo.ParseWithOptions(c.Title, c.Subtitle, nil, false, metainfo.ParseOptions{
				CustomIdentifiers: []string{"#"},
			})
		}
		expected := make(map[string]any, len(c.Target))
		for k, v := range c.Target {
			expected[k] = v
		}
		for k, v := range c.RustTarget {
			expected[k] = v
		}
		recOK := true
		for k, want := range expected {
			st.Assertions++
			var got any
			switch k {
			case "type":
				got = string(pm.Type)
			case "cn_name":
				got = pm.CNName
			case "en_name":
				got = pm.ENName
			case "year":
				got = pm.Year
			case "part":
				got = pm.Part
			case "season":
				got = metainfo.FormatSeasonString(pm)
			case "episode":
				got = metainfo.FormatEpisodeString(pm)
			case "restype":
				got = metainfo.FormatEditionCombined(pm)
			case "pix":
				got = pm.ResourcePix
			case "video_codec":
				got = pm.VideoEncode
			case "audio_codec":
				got = pm.AudioEncode
			case "fps":
				if pm.FPS != nil {
					got = *pm.FPS
				} else {
					got = nil
				}
			case "tmdbid":
				if pm.ExplicitTMDBID != nil {
					got = *pm.ExplicitTMDBID
				} else {
					got = nil
				}
			}
			if fieldEqual(k, got, want) {
				st.AssertionPassed++
			} else {
				recOK = false
				ckey := fmt.Sprintf("meta.%s|want=%v|got=%v", k, fmtVal(want), fmtVal(got))
				cl, ok := st.Clusters[ckey]
				if !ok {
					cl = &failCluster{Key: ckey}
					st.Clusters[ckey] = cl
				}
				cl.Count++
				if len(cl.Examples) < 3 {
					cl.Examples = append(cl.Examples, fmt.Sprintf("#%d title=%q path=%q", i, c.Title, c.Path))
				}
			}
		}
		if recOK {
			st.RecordPassed++
		}
	}
	st.Elapsed = time.Since(start)
	return st
}

func evalGroupCases(path string) datasetStats {
	st := datasetStats{Name: "groups_cases", Clusters: make(map[string]*failCluster)}
	data, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	var blocks []groupCaseBlock
	if err := json.Unmarshal(data, &blocks); err != nil {
		return st
	}
	start := time.Now()
	for _, b := range blocks {
		for _, g := range b.Groups {
			st.Records++
			st.Assertions++
			pm := metainfo.ParseTitle(g.Title, "")
			if strings.EqualFold(pm.ResourceTeam, g.Group) {
				st.RecordPassed++
				st.AssertionPassed++
			} else {
				ckey := fmt.Sprintf("group|want=%s|got=%s", g.Group, pm.ResourceTeam)
				cl, ok := st.Clusters[ckey]
				if !ok {
					cl = &failCluster{Key: ckey}
					st.Clusters[ckey] = cl
				}
				cl.Count++
				if len(cl.Examples) < 2 {
					cl.Examples = append(cl.Examples, g.Title)
				}
			}
		}
	}
	st.Elapsed = time.Since(start)
	return st
}

var reArchiveExpected = regexp.MustCompile(`([^/]+?)\s*\(((?:189\d|19\d{2}|20[0-3]\d))\)(?:\s*\{tmdb-(\d+)\})?/`)

func evalArchivePaths(path string) (total, okCount, badYears int, elapsed time.Duration, fails []string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var items []archiveRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		var r archiveRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err == nil {
			items = append(items, r)
		}
	}

	start := time.Now()
	parsed := make([]*domain.ParsedMedia, len(items))
	for i, it := range items {
		parsed[i] = metainfo.ParsePath(it.Title)
	}
	elapsed = time.Since(start)
	total = len(items)

	for i, it := range items {
		pm := parsed[i]
		if pm.Year != "" {
			if y, err := strconv.Atoi(pm.Year); err != nil || y < 1895 || y > 2035 {
				badYears++
			}
		}
		// 幂等性检查：检查反解析出的 Title、Year、TMDBID 与目录规范是否一致
		pass := pm.Title != ""
		if m := reArchiveExpected.FindStringSubmatch(it.Title); m != nil {
			wantYear := m[2]
			wantTMDB := m[3]
			if pm.Year != wantYear {
				pass = false
				if len(fails) < 20 {
					fails = append(fails, fmt.Sprintf("year want=%s got=%s path=%s", wantYear, pm.Year, it.Title))
				}
			}
			if wantTMDB != "" {
				if pm.ExplicitTMDBID == nil || strconv.Itoa(*pm.ExplicitTMDBID) != wantTMDB {
					pass = false
					if len(fails) < 20 {
						fails = append(fails, fmt.Sprintf("tmdb want=%s got=%v path=%s", wantTMDB, pm.ExplicitTMDBID, it.Title))
					}
				}
			}
		}
		if pass {
			okCount++
		} else if len(fails) < 20 {
			fails = append(fails, fmt.Sprintf("empty/mismatch title=%q year=%q path=%s", pm.Title, pm.Year, it.Title))
		}
	}
	return
}

func evalEdgeCorpus(corpusDir string) (total, badYears int, elapsed time.Duration) {
	files := []string{
		filepath.Join(corpusDir, "bt_and_edge_samples.jsonl"),
		filepath.Join(corpusDir, "site_rss_samples.jsonl"),
	}
	var items []archiveRecord
	for _, p := range files {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
		for sc.Scan() {
			var r archiveRecord
			if err := json.Unmarshal(sc.Bytes(), &r); err == nil {
				items = append(items, r)
			}
		}
		f.Close()
	}

	start := time.Now()
	for _, it := range items {
		pm := metainfo.ParseWithOptions(it.Title, it.Subtitle, nil, false, metainfo.ParseOptions{SiteLabels: it.Labels})
		if pm.Year != "" {
			if y, err := strconv.Atoi(pm.Year); err != nil || y < 1895 || y > 2035 {
				badYears++
			}
		}
	}
	elapsed = time.Since(start)
	total = len(items)
	return
}

func benchHundredCustomRules(gzPath string) float64 {
	// 构造 100 条真实风格用户自定义正则识别词（替换 / 屏蔽 / 集偏移混合）
	words := make([]string, 0, 100)
	for i := 0; i < 80; i++ {
		words = append(words, fmt.Sprintf(`(?i)\[CustomRulePrefix_%02d\] => Replacement_%02d`, i, i))
	}
	for i := 0; i < 10; i++ {
		words = append(words, fmt.Sprintf(`BlockNoiseToken_%02d`, i))
	}
	for i := 0; i < 10; i++ {
		words = append(words, fmt.Sprintf(`ShiftMarker_%02d <> EndMarker_%02d >> EP+%d`, i, i, i+1))
	}
	opts := metainfo.ParseOptions{CustomIdentifiers: words}

	f, err := os.Open(gzPath)
	if err != nil {
		return 0
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0
	}
	defer gz.Close()

	var samples []goldenRecord
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() && len(samples) < 2000 {
		var r goldenRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			samples = append(samples, r)
		}
	}
	if len(samples) == 0 {
		return 0
	}
	// 预热编译缓存
	metainfo.ParseWithOptions(samples[0].Title, samples[0].Subtitle, nil, false, opts)

	start := time.Now()
	for _, s := range samples {
		metainfo.ParseWithOptions(s.Title, s.Subtitle, nil, false, opts)
	}
	elapsed := time.Since(start)
	return float64(elapsed.Microseconds()) / float64(len(samples))
}

func printDatasetReport(st datasetStats, topN int) {
	fmt.Printf("\n[%s] records=%d/%d (%.2f%%) assertions=%d/%d (%.4f%%) elapsed=%v\n",
		st.Name, st.RecordPassed, st.Records, pct(st.RecordPassed, st.Records),
		st.AssertionPassed, st.Assertions, pct(st.AssertionPassed, st.Assertions),
		st.Elapsed.Round(time.Millisecond))
	if len(st.Clusters) == 0 {
		return
	}
	list := make([]*failCluster, 0, len(st.Clusters))
	for _, c := range st.Clusters {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count > list[j].Count
		}
		return list[i].Key < list[j].Key
	})
	for i, c := range list {
		if i >= topN {
			break
		}
		fmt.Printf("  #%02d (%4d) %s\n", i+1, c.Count, c.Key)
		for _, ex := range c.Examples {
			fmt.Printf("        %s\n", ex)
		}
	}
}

func pct(a, b int) float64 {
	if b == 0 {
		return 100
	}
	return float64(a) * 100.0 / float64(b)
}

// =========================================================================
// export-tslm: 一键导出带精确 []rune 码点偏移的 TSLM v2 微调训练 JSONL
// =========================================================================

type tslmExportEntity struct {
	Label  string `json:"label"`
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Text   string `json:"text"`
	Source string `json:"source"`
}

type tslmExportRow struct {
	Title      string             `json:"title"`
	Subtitle   string             `json:"subtitle,omitempty"`
	Dialect    string             `json:"dialect"`
	Confidence float64            `json:"confidence"`
	Entities   []tslmExportEntity `json:"entities"`
}

func runExportTSLM(args []string) {
	fs := flag.NewFlagSet("export-tslm", flag.ExitOnError)
	corpusDir := fs.String("corpus-dir", "testdata/corpus", "语料目录")
	outPath := fs.String("out", "", "导出 JSONL 文件路径（留空输出到 stdout）")
	limit := fs.Int("limit", 5000, "最大导出条数")
	minConf := fs.Float64("min-confidence", 0.85, "最低置信度门槛")
	_ = fs.Parse(args)

	var writer io.Writer = os.Stdout
	if *outPath != "" {
		f, err := os.Create(*outPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "创建导出文件失败: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()
		bw := bufio.NewWriter(f)
		defer bw.Flush()
		writer = bw
	}

	sources := []string{
		filepath.Join(*corpusDir, "bt_and_edge_samples.jsonl"),
		filepath.Join(*corpusDir, "site_rss_samples.jsonl"),
		filepath.Join(*corpusDir, "bt_pt_10k.jsonl.gz"),
	}

	exported := 0
	for _, src := range sources {
		if exported >= *limit {
			break
		}
		rows := readRawCorpusInputs(src, *limit-exported)
		for _, r := range rows {
			pm := metainfo.ParseTitle(r.Title, r.Subtitle)
			if pm.OverallConfidence < *minConf || pm.Title == "" {
				continue
			}
			ents := buildTSLMRuneEntities(r.Title, r.Subtitle, pm)
			if len(ents) == 0 {
				continue
			}
			line, _ := json.Marshal(tslmExportRow{
				Title:      r.Title,
				Subtitle:   r.Subtitle,
				Dialect:    string(pm.Dialect),
				Confidence: pm.OverallConfidence,
				Entities:   ents,
			})
			_, _ = writer.Write(line)
			_, _ = writer.Write([]byte("\n"))
			exported++
			if exported >= *limit {
				break
			}
		}
	}
	fmt.Fprintf(os.Stderr, "已导出 %d 条带精确 []rune 偏移的 TSLM 训练集样本\n", exported)
}

func readRawCorpusInputs(path string, maxCount int) []domain.RecognizeInput {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil
		}
		defer gz.Close()
		r = gz
	}
	var out []domain.RecognizeInput
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() && len(out) < maxCount {
		var rec struct {
			Title    string `json:"title"`
			Subtitle string `json:"subtitle"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Title != "" {
			out = append(out, domain.RecognizeInput{Title: rec.Title, Subtitle: rec.Subtitle})
		}
	}
	return out
}

func buildTSLMRuneEntities(title, subtitle string, pm *domain.ParsedMedia) []tslmExportEntity {
	var out []tslmExportEntity
	addSubstr := func(srcName, full, label, val string) {
		if val == "" || full == "" {
			return
		}
		idx := strings.Index(strings.ToLower(full), strings.ToLower(val))
		if idx < 0 {
			return
		}
		startR := utf8.RuneCountInString(full[:idx])
		endR := startR + utf8.RuneCountInString(full[idx:idx+len(val)])
		out = append(out, tslmExportEntity{
			Label:  label,
			Start:  startR,
			End:    endR,
			Text:   string([]rune(full)[startR:endR]),
			Source: srcName,
		})
	}
	addSubstr("title", title, "TITLE_CN", pm.CNName)
	addSubstr("title", title, "TITLE_EN", pm.ENName)
	addSubstr("title", title, "YEAR", pm.Year)
	addSubstr("title", title, "RESOLUTION", pm.ResourcePix)
	addSubstr("title", title, "SOURCE", pm.ResourceType)
	addSubstr("title", title, "VIDEO_CODEC", pm.VideoEncode)
	addSubstr("title", title, "AUDIO_CODEC", pm.AudioEncode)
	addSubstr("title", title, "WEB_SOURCE", pm.WebSource)
	addSubstr("title", title, "RELEASE_GROUP", pm.ResourceTeam)
	if pm.ContentVariant != "" {
		addSubstr("title", title, "CONTENT_VARIANT", string(pm.ContentVariant))
	}
	if subtitle != "" && pm.CNName != "" {
		addSubstr("subtitle", subtitle, "TITLE_CN", pm.CNName)
	}
	return out
}

func runFilterBench(args []string) {
	fs := flag.NewFlagSet("filter-bench", flag.ExitOnError)
	corpusDir := fs.String("corpus-dir", "testdata/corpus", "语料目录")
	_ = fs.Parse(args)

	profile := domain.StructuredFilterProfile{
		Name:            "4K-Dolby-Standard",
		Enabled:         true,
		UpgradeMinDelta: 15,
		L1: domain.L1HardGates{
			BlockedSources: []string{"CAM", "TS", "DVD"},
			BlockDVP5:      true,
		},
		L2Tiers: []domain.L2QualityTier{
			{Name: "4K Remux", Resolutions: []string{"4K"}, Sources: []string{"REMUX"}},
			{Name: "4K Encode/Web", Resolutions: []string{"4K"}},
			{Name: "1080p", Resolutions: []string{"1080p"}},
		},
		L3Weights: []domain.L3WeightRule{
			{ID: "dvp8", Label: "DVP8", Feature: "dvp8", Weight: 40},
			{ID: "hdr", Label: "HDR", Feature: "hdr", Weight: 20},
			{ID: "cnsub", Label: "中字", Feature: "chinese_sub", Weight: 30},
			{ID: "atmos", Label: "Atmos", Feature: "atmos", Weight: 15},
		},
	}

	inputs := readRawCorpusInputs(filepath.Join(*corpusDir, "subtitle_10k.jsonl.gz"), 10000)
	parsed := make([]*domain.ParsedMedia, len(inputs))
	torrents := make([]*domain.TorrentInfo, len(inputs))
	for i, in := range inputs {
		parsed[i] = metainfo.ParseTitle(in.Title, in.Subtitle)
		torrents[i] = &domain.TorrentInfo{Title: in.Title, Description: in.Subtitle, Size: 8 << 30}
	}

	start := time.Now()
	passed := 0
	for i := range inputs {
		dec := filter.EvaluateProfile(profile, parsed[i], torrents[i])
		if dec.Passed {
			passed++
		}
	}
	elapsed := time.Since(start)
	fmt.Printf("Filter bench: %d samples, passed=%d, elapsed=%v (%.0f samples/sec)\n",
		len(inputs), passed, elapsed.Round(time.Millisecond), float64(len(inputs))/elapsed.Seconds())
}
