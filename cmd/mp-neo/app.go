package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/keylock"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mcp"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo/extmodel"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
	"github.com/4Nest/moviepilot-neo-go/internal/workflow"
)

const (
	// 原版公开只读元数据 API Key 兜底（当 systemconfig 与环境未显式配置时自动启用）
	defaultTMDBAPIKey   = "db55323b8d3e4154498498a75642b381"
	defaultTVDBV4APIKey = "ed2aa66b-7899-4677-92a7-67bc9ce3d93a"
)

// App 持有 MoviePilot-Neo-Go 单二进制全部 L1~L4 运行期实例与优雅停机资源。
type App struct {
	Bootstrap      *config.BootstrapConfig
	Config         *config.Manager
	DB             *db.DB
	Logs           *logging.Manager
	Cache          cache.Store
	Bus            *eventbus.Bus
	Auth           *auth.Service
	APIServer      *api.Server
	Scheduler      *scheduler.Scheduler
	Cloud115       *cloud115.Client
	StrmWriter     *strm.Writer
	PluginMgr      *pluginhost.Manager
	Notifier       *notify.Dispatcher
	TGHandler      *notify.TelegramInteractionHandler
	Downloader     *downloader.MultiManager
	MediaServer    *mediaserver.Manager
	TMDBClient     *metadata.TMDBClient
	MetaAggregator *metadata.Aggregator
	TransferChain  *chain.TransferChain
	SubscribeChain *chain.SubscribeChain
	SubscribeRepo  *chain.DBSubscribeRepository
	NeoWarpCtrl    *neoWarpController
	SubUnbind      func()
	EventUnsubs    []func()
}

// AppOptions 允许测试与后续扩展（如 Phase 2 NeoLex v2 / Filter 引擎）注入自定义依赖。
type AppOptions struct {
	ConfigDir               string
	EchoStderr              bool
	DisablePlugins          bool
	Recognizer              domain.MediaRecognizer
	Filter                  domain.TorrentFilter
	NowFunc                 func() time.Time
	NewSubscribeCooldown    *time.Duration
	ScheduleSearchDelayFunc func(ctx context.Context) error
}

// BuildApp 完成 Phase 1/3/4/5 全量底座与业务引擎装配（同时预留 L0 MediaRecognizer / TorrentFilter 挂点）。
func BuildApp(ctx context.Context, opts AppOptions) (*App, error) {
	// 1. 加载纯引导配置（只读解析 app.env，绝不改写原文件）
	boot, err := config.LoadBootstrap(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("加载启动配置失败: %w", err)
	}
	if err := os.MkdirAll(boot.ConfigDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建配置目录失败: %w", err)
	}

	// 2. 初始化 NeoLog v2（13 隔离板块 + JSONL + zstd 归档）
	logMgr, err := logging.NewManager(logging.Config{
		LogDir:       boot.LogDir,
		DefaultLevel: "INFO",
		EchoStderr:   opts.EchoStderr,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化 NeoLog v2 失败: %w", err)
	}
	sysLog := logMgr.Logger(domain.ScopeSystem)

	// 3. 初始化数据库读写分离双池（存量 user.db 自动 VACUUM INTO 快照留 3 份）
	database, err := db.Open(ctx, db.Config{
		Type:           boot.DBType,
		SQLitePath:     boot.DBSQLitePath,
		WALEnable:      boot.DBWALEnable,
		PGHost:         boot.DBPGHost,
		PGPort:         boot.DBPGPort,
		PGDatabase:     boot.DBPGDatabase,
		PGUsername:     boot.DBPGUsername,
		PGPassword:     boot.DBPGPassword,
		PGSSLMode:      boot.DBPGSSLMode,
		PoolSize:       boot.DBPoolSize,
		MaxOverflow:    boot.DBMaxOverflow,
		PoolRecycleSec: boot.DBPoolRecycle,
		AutoBackupKeep: 3,
	})
	if err != nil {
		_ = logMgr.Close(context.Background())
		return nil, fmt.Errorf("初始化数据库失败: %w", err)
	}
	if database.LastBackupPath != "" {
		sysLog.InfoContext(ctx, "检测到存量 SQLite 数据库，已完成自动在线快照备份", "backup_path", database.LastBackupPath)
	}

	// 4. 首次启动只读吸收旧 app.env 业务配置进 systemconfig 并记录废弃项清理
	cfgMgr := config.NewManager(boot, database)
	if report, err := cfgMgr.AbsorbLegacyEnv(ctx); err != nil {
		sysLog.WarnContext(ctx, "只读吸收旧 app.env 遇到警告", "error", err.Error())
	} else {
		if len(report.AbsorbedKeys) > 0 {
			sysLog.InfoContext(ctx, "已完成旧 app.env 业务配置只读吸收至 systemconfig（原文件未修改）", "absorbed_count", len(report.AbsorbedKeys))
		}
		if len(report.IgnoredDeprecated) > 0 {
			sysLog.InfoContext(ctx, "已自动忽略历史废弃配置项", "deprecated_keys", report.IgnoredDeprecated)
		}
	}
	// 4a. 启动时将 LOG_MAX_FILE_SIZE（MB）应用至 NeoLog v2 单文件轮转阈值
	applyLogRotateSizeFromConfig(ctx, cfgMgr, logMgr)

	// 5. 初始化 L1 通用设施（Cache / EventBus / KeyLock）与 Phase 2 识别/过滤/二级分类引擎
	lruCache := cache.NewShardedLRU(4096, 16)
	bus := eventbus.New(512)
	pathMutex := keylock.NewPathMutex()
	subLock := keylock.NewSubscribeLock()

	// 5a. 自动执行存量过滤规则无损迁移（CustomFilterRules/UserFilterRuleGroups -> StructuredFilterProfiles，二次幂等跳过）
	if migReport, migErr := filter.MigrateFromStore(ctx, database); migErr != nil {
		sysLog.WarnContext(ctx, "存量过滤规则迁移出现警告", "error", migErr.Error())
	} else if migReport != nil && !migReport.AlreadyMigrated && migReport.MigratedCount > 0 {
		sysLog.InfoContext(ctx, "已完成存量过滤规则组无损迁移", "migrated_count", migReport.MigratedCount)
	}

	lexEngine := metainfo.NewEngine(api.LoadNeoLexOptions(ctx, database))
	extClient := extmodel.NewClient(api.LoadExtModelConfig(ctx, database))
	var recognizer domain.MediaRecognizer = extmodel.NewHybridRecognizer(lexEngine, extClient)
	if opts.Recognizer != nil {
		recognizer = opts.Recognizer
	}
	filterEngine := filter.NewEngine(api.LoadStructuredFilterProfiles(ctx, database))
	filterEngine.SetCustomRules(api.LoadCustomFilterRules(ctx, database))
	api.SyncAllSceneFilterRuleGroups(ctx, database, filterEngine)
	var torrentFilter domain.TorrentFilter = filterEngine
	if opts.Filter != nil {
		torrentFilter = opts.Filter
	}
	catMatcher, catErr := metainfo.NewCategoryMatcherFromFile(filepath.Join(boot.ConfigDir, "category.yaml"), api.DefaultCategoryYAML)
	if catErr != nil {
		sysLog.WarnContext(ctx, "初始化二级分类 category.yaml 警告", "error", catErr.Error())
	}
	localProber := metainfo.NewLocalProber(metainfo.ProbeOptions{})

	// 6. 初始化 L2 站点包、离线宽限站点认证（零阻塞启动）与健康哨兵
	siteReg, err := indexer.NewBundleRegistry(boot.ConfigDir)
	if err != nil {
		sysLog.WarnContext(ctx, "加载站点资产包警告（将以空包继续）", "error", err.Error())
	}
	siteAuthMgr := indexer.NewSiteAuthManager(indexer.SiteAuthOptions{
		Registry:  siteReg,
		Store:     database,
		Events:    bus,
		SecretKey: boot.SecretKey,
		SiteCookieLookup: func(lookupCtx context.Context, dom string) (string, string) {
			rows, lerr := database.ListSites(lookupCtx)
			if lerr != nil {
				return "", ""
			}
			want := indexer.NormalizeDomain(dom)
			for _, row := range rows {
				if !row.IsActive {
					continue
				}
				if indexer.NormalizeDomain(row.Domain) == want || indexer.NormalizeDomain(row.URL) == want {
					if strings.TrimSpace(row.Cookie) != "" {
						return row.Cookie, row.UA
					}
				}
			}
			return "", ""
		},
	})
	// 零启动网络阻塞验签：命中 30 天 HMAC 宽限票据毫秒解锁 auth_level=2 并后台异步复验
	if st := siteAuthMgr.Bootstrap(ctx); st.AuthLevel >= 2 {
		sysLog.InfoContext(ctx, "站点认证启动验签通过", "auth_level", st.AuthLevel, "in_grace_mode", st.InGraceMode)
	}
	siteSentinel := indexer.NewSiteHealthSentinel(bus)
	siteSentinel.SetLogger(logMgr.Logger(domain.ScopeSearch))
	spiderReg := indexer.NewSpiderRegistry(nil, nil)
	userDataEng := indexer.NewUserDataEngine(nil)
	searchEng := indexer.NewSearchEngine(spiderReg, siteSentinel)
	searchEng.SetLogger(logMgr.Logger(domain.ScopeSearch))

	// 7. 初始化 L2 认证服务（接入 SiteAuthProvider；优先承接 Web 设置页保存过的 API_TOKEN）
	if rawTok, ok, _ := database.GetConfig(ctx, config.EnvConfigKeyPrefix+"API_TOKEN"); ok {
		if s, isStr := rawTok.(string); isStr && strings.TrimSpace(s) != "" {
			boot.APIToken = strings.TrimSpace(s)
		}
	}
	authSvc := auth.NewService(boot, database, logMgr, nil, siteAuthMgr)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		_ = database.Close()
		_ = logMgr.Close(context.Background())
		return nil, fmt.Errorf("初始化超级管理员失败: %w", err)
	}

	// 8. 初始化 L2 通知中心（1000 容量有界异步队列；必须使用独立长生命周期 ctx，避免启动 startupCtx 取消提前杀死异步发送 Worker）
	notifLog := logMgr.Logger(domain.ScopeNotification)
	notifier := notify.NewDispatcher(notify.QueueOptions{
		Capacity: notify.DefaultQueueCapacity,
		Logger:   notifLog,
	})
	var notifReloadMu sync.Mutex
	reloadNotifiersLocked := func(c context.Context) *notify.TelegramClient {
		notifReloadMu.Lock()
		defer notifReloadMu.Unlock()
		return loadNotifiersFromDB(c, database, notifier, sysLog, notifLog)
	}
	tgClient := reloadNotifiersLocked(ctx)
	notifier.Start(context.Background())
	tplSandbox := notify.NewTemplateSandbox()

	// 9. 初始化 L2 下载器、全源元数据聚合器（TMDB/Douban/Bangumi/AniList/TVDB）、媒体服务器管理器
	dlMgr := downloader.NewMultiManager(nil)
	dlMgr.SetLogger(logMgr.Logger(domain.ScopeDownload))
	loadDownloadersFromDB(ctx, database, dlMgr, sysLog)
	loadDownloaderTagPoliciesFromDB(ctx, database, cfgMgr, dlMgr, sysLog)

	tmdbKey := strings.TrimSpace(cfgMgr.GetString(ctx, "TMDB_API_KEY", ""))
	if tmdbKey == "" {
		tmdbKey = defaultTMDBAPIKey
	}
	tvdbKey := strings.TrimSpace(cfgMgr.GetString(ctx, "TVDB_V4_API_KEY", ""))
	if tvdbKey == "" {
		tvdbKey = defaultTVDBV4APIKey
	}
	tmdbCli := metadata.NewTMDBClient(metadata.TMDBConfig{APIKeyOrToken: tmdbKey})
	tvdbCli := metadata.NewTVDBClient(metadata.TVDBConfig{APIKey: tvdbKey})
	doubanCli := metadata.NewDoubanClient(metadata.DoubanConfig{})
	bangumiCli := metadata.NewBangumiClient(metadata.BangumiConfig{})
	anilistCli := metadata.NewAniListClient(metadata.AniListConfig{})
	var metaReloadMu sync.Mutex
	reloadMetadataLocked := func(c context.Context) {
		metaReloadMu.Lock()
		defer metaReloadMu.Unlock()
		applyMetadataHTTPAndDomainConfig(c, cfgMgr, database, tmdbCli, tvdbCli, doubanCli, bangumiCli, anilistCli)
	}
	reloadMetadataLocked(ctx)
	metaAgg := metadata.NewAggregator(metadata.AggregatorConfig{
		TMDB:    tmdbCli,
		TVDB:    tvdbCli,
		Douban:  doubanCli,
		Bangumi: bangumiCli,
		AniList: anilistCli,
		Logger:  logMgr.Logger(domain.ScopeMetadata),
	})

	msMgr := mediaserver.NewManager(30*time.Second, bus)
	msMgr.SetLogger(logMgr.Logger(domain.ScopeMediaServer))
	loadMediaServersFromDB(ctx, database, msMgr, sysLog)

	// 10. 初始化 L2 115 客户端、目录树同步、STRM 套件与 Emby 删片二次确认处理器
	oauthServerURL := strings.TrimSpace(os.Getenv("U115_AUTH_SERVER"))
	if oauthServerURL == "" {
		if v, ok, _ := database.GetConfig(ctx, "U115_AUTH_SERVER"); ok {
			if s, isStr := v.(string); isStr && strings.TrimSpace(s) != "" {
				oauthServerURL = strings.TrimSpace(s)
			}
		}
	}
	cloud115Log := logMgr.Logger(domain.ScopeCloud115)
	cloudClient := cloud115.NewClient(cloud115.Config{
		StorageSlug:    "u115",
		OAuthServerURL: oauthServerURL,
		EventPublisher: bus,
		Notifier:       notifier,
		TreeStore:      api.NewDBCloudTreeStore(database),
		OfflineStore:   api.NewDBOfflineTaskStore(database),
		Logger:         cloud115Log,
		OnOpenAPITokenUpdate: func(cred cloud115.OpenAPICredential) {
			api.PersistCloud115OpenAPIToDB(database, cred)
		},
		OnCookieUpdate: func(app cloud115.CookieChannelApp, cookie string) {
			api.PersistCloud115CookieToDB(database, app, cookie)
		},
	})
	api.LoadCloud115CredentialsFromDB(ctx, database, cloudClient)
	api.LoadCloud115GuardStateFromDB(ctx, database, cloudClient)
	if q := cloudClient.QoS(); q != nil {
		q.SetOnGuardChange(func(snap cloud115.PersistedGuardSnapshot) {
			api.PersistCloud115GuardStateToDB(database, snap)
		})
	}
	treeSync := cloud115.NewTreeSynchronizer(cloudClient, nil)
	treeSync.SetLogger(cloud115Log)

	defaultMediaRoot := filepath.Join(boot.ConfigDir, "media")
	localRoot := resolveLocalLibraryRoot(ctx, database, defaultMediaRoot)
	defaultStrmRoot := filepath.Join(boot.ConfigDir, "strm")
	defaultRedirectBaseURL := buildDefaultRedirectBaseURL(boot.Host, boot.Port)
	strmRtCfg := api.LoadStrmRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL)

	projector := domain.PathProjector{
		LocalRoot: localRoot,
		CloudRoot: "/media",
		StrmRoot:  strmRtCfg.StrmOutputDir,
	}
	strmWriter := strm.NewWriter(strm.WriterConfig{
		Projector:       projector,
		RedirectBaseURL: strmRtCfg.EffectiveRedirectURL,
		URLTemplate:     strmRtCfg.StrmURLTemplate,
		SigningSecret:   boot.ResourceSecretKey,
		Store:           database,
		Refresher:       msMgr,
		Publisher:       bus,
		Logger:          cloud115Log,
	})
	strmProber := strm.NewMediaInfoProber(database, cloudClient)
	auditChecker := newCloudExistenceChecker(database, cloudClient, true)
	healChecker := newCloudExistenceChecker(database, cloudClient, false)
	strmAuditor := strm.NewAuditor(strmWriter, database, projector, strm.DefaultLibraryPartitions, auditChecker)
	strmAuditor.SetBatchCheckerFactory(newBatchCloudExistenceCheckerFactory(database, cloudClient))
	strmAuditor.SetLogger(cloud115Log)
	strmGenerator := newStrmGenerator(strmWriter, database, cloudClient, cloud115Log)
	shareMounter := strm.NewShareMounter(strmWriter, database)
	playHealth := strm.NewPlayHealthMonitor(strmWriter, database, healChecker, 3)
	playHealth.SetLogger(cloud115Log)
	redirectHandler := strm.NewRedirectHandler(cloudClient, database, playHealth, boot.ResourceSecretKey)
	redirectHandler.SetLogger(cloud115Log)

	syncDelCfg := api.LoadSyncDeleteRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL)
	webhookProc := &mediaserver.WebhookProcessor{
		DeleteConfirmEnabled: syncDelCfg.Enabled,
		ConfirmStore:         api.NewDBDeleteConfirmStore(database),
		StrmStore:            database,
		FindStrmsByPrefix:    database.ListStrmByPathPrefix,
		Notifier:             notifier,
		Publisher:            bus,
		Logger:               logMgr.Logger(domain.ScopeMediaServer),
		OnExecuteDelete: func(delCtx context.Context, rec *mediaserver.DeleteConfirmRecord, deleteCloud bool) error {
			// 支持单条 .strm 以及整季/整剧/电影目录前缀批量同步删除
			var targets []domain.StrmRecord
			if rec.StrmPath != "" {
				if list, err := database.ListStrmByPathPrefix(delCtx, rec.StrmPath); err == nil && len(list) > 0 {
					targets = list
				}
			}
			deleteCloudTarget := func(targetPath, knownFileID string) error {
				fid := strings.TrimSpace(knownFileID)
				if cItem, err := cloudClient.GetItemStrict(delCtx, targetPath); err == nil && cItem != nil {
					if derr := cloudClient.Delete(delCtx, *cItem); derr != nil {
						return derr
					}
					delID := strings.TrimSpace(cItem.FileID)
					if delID == "" {
						delID = fid
					}
					if delID != "" {
						_ = database.DeleteCloudFileCache(delCtx, "u115", delID)
					}
					return nil
				}
				if fid != "" {
					if derr := cloudClient.Delete(delCtx, cloud115.FileItem{FileID: fid, Path: targetPath}); derr != nil {
						return derr
					}
					_ = database.DeleteCloudFileCache(delCtx, "u115", fid)
				}
				return nil
			}
			if len(targets) > 0 {
				var firstErr error
				seenCloud := make(map[string]bool)
				for _, item := range targets {
					if item.StrmPath != "" {
						if err := strmWriter.SafeDeleteStrm(delCtx, item.StrmPath); err != nil {
							_ = os.Remove(item.StrmPath)
							_ = database.DeleteStrmByPath(delCtx, item.StrmPath)
						}
					}
					if deleteCloud && (item.CloudPath != "" || item.RemoteFileID != "") {
						key := item.CloudPath
						if key == "" {
							key = item.RemoteFileID
						}
						if !seenCloud[key] {
							seenCloud[key] = true
							if derr := deleteCloudTarget(item.CloudPath, item.RemoteFileID); derr != nil && firstErr == nil {
								firstErr = derr
							}
						}
					}
				}
				return firstErr
			}
			if rec.StrmPath != "" {
				if err := strmWriter.SafeDeleteStrm(delCtx, rec.StrmPath); err != nil {
					_ = os.Remove(rec.StrmPath)
					_ = database.DeleteStrmByPath(delCtx, rec.StrmPath)
				}
			}
			if deleteCloud && rec.CloudPath != "" {
				return deleteCloudTarget(rec.CloudPath, "")
			}
			return nil
		},
	}
	webhookProc.SetSyncDeletePolicy(syncDelCfg.ToPolicy())

	// 11. 初始化 Neo-Warp Emby/Jellyfin 302 反代控制器（若数据库或环境变量启用则自动拉起独立端口）
	neoWarpCtrl := newNeoWarpController(boot.ResourceSecretKey, cloudClient, database, msMgr, logMgr)
	autoStartNeoWarpIfConfigured(ctx, database, neoWarpCtrl, sysLog)

	// 12. 初始化 L3 业务编排链（Site / Media / Search / Transfer / Subscribe）
	siteRepo := chain.NewDBSiteRepository(database)
	subRepo := chain.NewDBSubscribeRepository(database)
	transferStore := chain.NewDBTransferHistoryStore(database)

	siteChain := chain.NewSiteChain(siteReg, siteAuthMgr, siteSentinel, userDataEng, siteRepo)
	siteChain.SetLogger(logMgr.Logger(domain.ScopeSearch))
	metaAdapter := chain.NewMetadataAggregatorAdapter(metaAgg, tmdbCli)
	mediaChain := chain.NewMediaChain(recognizer, metaAdapter)
	if catMatcher != nil {
		mediaChain.SetCategorizer(catMatcher.MatchMediaInfo)
	}
	dlAdapter := chain.NewDownloaderDispatcherAdapter(dlMgr).
		WithHistoryDB(database).
		WithRecognizer(recognizer).
		WithLogger(logMgr.Logger(domain.ScopeDownload)).
		WithDownloadDirResolver(func(rctx context.Context, sub *chain.SubscribeRecord, _ domain.TorrentInfo) string {
			if sub == nil {
				return ""
			}
			cat := ""
			if sub.TMDBID > 0 && mediaChain != nil {
				dctx, cancel := context.WithTimeout(rctx, 3*time.Second)
				detail, err := mediaChain.GetDetail(dctx, "tmdb", strconv.Itoa(sub.TMDBID), sub.Type)
				cancel()
				if err == nil && detail != nil {
					cat = strings.TrimSpace(detail.Category)
					if cat == "" && catMatcher != nil {
						cat = strings.TrimSpace(catMatcher.MatchMediaInfo(detail))
					}
				}
			}
			return resolveDownloadDirForMedia(rctx, database, sub.Type, cat)
		})
	searchChain := chain.NewSearchChain(siteChain, searchEng, recognizer, torrentFilter)
	searchChain.SetLogger(logMgr.Logger(domain.ScopeSearch))
	uploadPol := api.LoadCloud115UploadPolicy(ctx, database)
	transferChain := chain.NewTransferChain(chain.TransferChainDeps{
		Projector:  projector,
		PathMutex:  pathMutex,
		LocalExec:  &localTransferExecutor{},
		CloudExec:  &cloudExecAdapter{client: cloudClient},
		StrmWriter: &strmWriterAdapter{writer: strmWriter},
		StrmPathResolver: func(cloudPath string, rel domain.MediaRelPath, proj domain.PathProjector) string {
			curCfg := api.LoadStrmRuntimeConfig(context.Background(), database, defaultStrmRoot, defaultRedirectBaseURL)
			return api.ResolveStrmPathForCloud(cloudPath, rel, curCfg, proj)
		},
		StrmFollowSubtitles: func() bool {
			return api.LoadStrmRuntimeConfig(context.Background(), database, defaultStrmRoot, defaultRedirectBaseURL).StrmFollowSubtitles
		},
		Prober:       &localProberAdapter{prober: localProber},
		StrmStore:    database,
		HistoryStore: transferStore,
		Refresher:    msMgr,
		Events:       bus,
		Logger:       logMgr.Logger(domain.ScopeTransfer),
		UploadPolicy: &uploadPol,
	})
	applyStrmRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL, localRoot, strmWriter, strmAuditor, treeSync, transferChain)

	// 13. 初始化 Go 插件宿主（扫描 <CONFIG_DIR>/plugins，注入阶段 A/B 全量能力桥与 EventBus，挂载 auth.SetPluginHooks，超管自动豁免）
	var pluginMgr *pluginhost.Manager
	var pluginCaps pluginhost.Capabilities
	if !opts.DisablePlugins {
		pluginCaps = api.NewFullPluginCapabilities(api.PluginCapabilitiesDeps{
			DB:                     database,
			Logs:                   logMgr,
			Bus:                    bus,
			Downloader:             dlMgr,
			MediaServer:            msMgr,
			SubscribeChain:         nil,
			SubscribeRepo:          subRepo,
			Notifier:               notifier,
			Cloud115:               cloudClient,
			StrmWriter:             strmWriter,
			Recognizer:             recognizer,
			MediaChain:             mediaChain,
			TMDB:                   tmdbCli,
			DefaultMediaRoot:       defaultMediaRoot,
			DefaultStrmRoot:        defaultStrmRoot,
			DefaultRedirectBaseURL: defaultRedirectBaseURL,
			StreamSignSecret:       boot.ResourceSecretKey,
		})
		pm, pmErr := pluginhost.NewManager(pluginhost.Config{
			PluginsDir:         filepath.Join(boot.ConfigDir, "plugins"),
			ConfigDir:          boot.ConfigDir,
			CoreVersion:        config.AppVersion,
			Superuser:          boot.Superuser,
			ProxySignSecret:    []byte(boot.ResourceSecretKey),
			EnableInternalCron: true,
		}, pluginCaps)
		if pmErr != nil {
			sysLog.WarnContext(ctx, "初始化插件宿主警告", "error", pmErr.Error())
		} else {
			pluginMgr = pm
			authSvc.SetPluginHooks(pluginMgr)
			if err := pluginMgr.StartAll(ctx); err != nil {
				sysLog.WarnContext(ctx, "启动外挂插件子进程存在警告", "error", err.Error())
			}
		}
	}

	// 14. 初始化 SubscribeChain（接通 EventBus 全通道入库自动回消，并回填插件宿主订阅能力）
	var pluginHooks domain.PluginHookInvoker
	if pluginMgr != nil {
		pluginHooks = pluginMgr
	}
	subNowFunc := opts.NowFunc
	if subNowFunc == nil {
		subNowFunc = time.Now
	}
	newSubCooldown := chain.DefaultNewSubscribeCooldown
	if opts.NewSubscribeCooldown != nil {
		newSubCooldown = *opts.NewSubscribeCooldown
	}
	// 默认关闭 15–45s 全局串行硬睡（限速改由 SearchEngine 的 Per-Site 并发信号量与流控哨兵按域名精准执行），
	// 仅保留显式注入 opts.ScheduleSearchDelayFunc 供单测控制节流。
	scheduleSearchDelay := opts.ScheduleSearchDelayFunc

	libraryChecker := &dbAndMediaServerLibraryChecker{
		database: database,
		msMgr:    msMgr,
		logger:   logMgr.Logger(domain.ScopeSubscribe),
	}
	subChain := chain.NewSubscribeChain(chain.SubscribeChainDeps{
		Repo:           subRepo,
		Dispatcher:     dlAdapter,
		SearchChain:    searchChain,
		MediaChain:     mediaChain,
		LibraryChecker: libraryChecker,
		Recognizer:     recognizer,
		Filter:      torrentFilter,
		StrmStore:   database,
		PluginHooks: pluginHooks,
		Events:                bus,
		SubLock:               subLock,
		DetailSubtitleFetcher: spiderReg.FetchDetailSubtitle,
		NowFunc:               subNowFunc,
		Logger:      logMgr.Logger(domain.ScopeSubscribe),
		DefaultSiteIDs: func(c context.Context) []int64 {
			if ids, _ := loadRssSiteIDsFromDB(c, database, siteChain); len(ids) > 0 {
				return ids
			}
			return loadIndexerSiteIDsFromDB(c, database, siteChain)
		},
		CategoryRulesProvider: func(c context.Context) []chain.SubscribeCategoryRule {
			return loadSubscribeCategoryRulesFromDB(c, database)
		},
		BackfillFieldsProvider: func(c context.Context) []string {
			return loadSubscribeDownloadBackfillFromDB(c, database)
		},
	})
	api.BindPluginSubscribeChain(pluginCaps, subChain)
	subUnbind := subChain.BindEvents(bus)

	// 15. 初始化工作流 DAG 执行器、Simulate 沙盒与 11 项内置防重入调度器
	wfReg := workflow.NewRegistry()
	wfDeps := &workflow.ActionDeps{
		ConfigStore:    database,
		Recognizer:     recognizer,
		TorrentFilter:  torrentFilter,
		PluginGateway:  pluginMgr,
		PluginActions:  api.NewWorkflowPluginActionAdapter(pluginMgr),
		EventPublisher: bus,
		Notifier:       notifier,
		Logger:         logMgr.Logger(domain.ScopeWorkflow),
		Media: &workflowMediaGateway{
			mediaChain:  mediaChain,
			metaAdapter: metaAdapter,
			metaAgg:     metaAgg,
			database:    database,
			catMatcher:  catMatcher,
			libChecker:  libraryChecker,
		},
		Search: &workflowSearchGateway{
			searchChain: searchChain,
			database:    database,
			siteChain:   siteChain,
		},
		RSS: &workflowRSSGateway{
			database: database,
		},
		Download: &workflowDownloadGateway{
			dlMgr:      dlMgr,
			dlAdapter:  dlAdapter,
			bus:        bus,
			recognizer: recognizer,
		},
		Subscribe: &workflowSubscribeGateway{
			subChain: subChain,
			subRepo:  subRepo,
		},
		Storage: &workflowStorageGateway{
			cloudClient: cloudClient,
		},
		Transfer: &workflowTransferGateway{
			database:         database,
			transferChain:    transferChain,
			mediaChain:       mediaChain,
			recognizer:       recognizer,
			catMatcher:       catMatcher,
			defaultMediaRoot: defaultMediaRoot,
		},
		Superuser: boot.Superuser,
	}
	wfEngine := workflow.NewEngine(wfReg, wfDeps)
	wfSim := workflow.NewSimulator(wfReg, wfDeps)

	sched := scheduler.New(scheduler.Options{
		HistoryStore:   api.NewDBSchedulerHistoryStore(database),
		KeepPerJob:     scheduler.DefaultHistoryKeepPerJob,
		EventPublisher: bus,
		Logger:         logMgr.Logger,
	})
	tfJobDeps := transferJobDeps{
		DB:               database,
		Config:           cfgMgr,
		Downloader:       dlMgr,
		MediaChain:       mediaChain,
		Recognizer:       recognizer,
		CategoryMatcher:  catMatcher,
		TransferChain:    transferChain,
		SubscribeChain:   subChain,
		SubscribeRepo:    subRepo,
		EventBus:         bus,
		DefaultMediaRoot: defaultMediaRoot,
		Logger:           logMgr.Logger(domain.ScopeTransfer),
	}
	registerBuiltinSchedulerJobs(sched, siteChain, subChain, subRepo, mediaChain, msMgr, treeSync, strmWriter, strmAuditor, strmProber, cloudClient, transferChain, defaultMediaRoot, defaultStrmRoot, defaultRedirectBaseURL, cfgMgr, lruCache, bus, lexEngine, database, tfJobDeps, cloud115Log, subNowFunc, newSubCooldown, scheduleSearchDelay)
	wfTriggerUnsub := api.BootstrapWorkflowTriggers(ctx, database, sched, wfEngine, bus, logMgr.Logger(domain.ScopeWorkflow))
	sched.Start()

	// 16. 初始化 Telegram 统一交互回调分发器（#34/#35：删片三按钮 + EmbyUserManager 审批三按钮 + 入库链接）
	tgHandler := api.NewTelegramInteractionHandler(logMgr, bus, webhookProc, cloudClient, pluginMgr)

	// 17. 初始化 MCP 2.0 Streamable HTTP 网关（mpm_ SHA-256 个人令牌实时权限裁剪）
	baseDeps := api.Dependencies{
		Config:            cfgMgr,
		DB:                database,
		Logs:              logMgr,
		Cache:             lruCache,
		Bus:               bus,
		Auth:              authSvc,
		Recognizer:        recognizer,
		Filter:            torrentFilter,
		LexEngine:         lexEngine,
		FilterEngine:      filterEngine,
		ExtModelClient:    extClient,
		CategoryMatcher:   catMatcher,
		LocalProber:       localProber,
		SiteRegistry:      siteReg,
		SiteAuthMgr:       siteAuthMgr,
		SiteSentinel:      siteSentinel,
		SearchEngine:      searchEng,
		Downloader:        dlMgr,
		Metadata:          metaAgg,
		Notifier:          notifier,
		TemplateSandbox:   tplSandbox,
		TelegramClient:    tgClient,
		TelegramHandler:   tgHandler,
		SiteChain:         siteChain,
		MediaChain:        mediaChain,
		SearchChain:       searchChain,
		TransferChain:     transferChain,
		SubscribeChain:    subChain,
		SubscribeRepo:     subRepo,
		WorkflowEngine:    wfEngine,
		WorkflowSim:       wfSim,
		Scheduler:         sched,
		Cloud115:               cloudClient,
		TreeSync:               treeSync,
		StrmWriter:             strmWriter,
		StrmAuditor:            strmAuditor,
		StrmProber:             strmProber,
		StrmGenerator:          strmGenerator,
		PlayHealth:             playHealth,
		ShareMounter:           shareMounter,
		RedirectHandler:        redirectHandler,
		DefaultStrmRoot:        defaultStrmRoot,
		DefaultRedirectBaseURL: defaultRedirectBaseURL,
		MediaProxyCtrl:         neoWarpCtrl,
		MediaServer:       msMgr,
		WebhookProc:       webhookProc,
		PluginManager:     pluginMgr,
		PluginHost:        pluginMgr,
		SiteAuth:          siteAuthMgr,
		DashboardProvider: api.NewDashboardProvider(dlMgr, sched),
	}

	mcpAuth := mcp.NewAuthenticator(mcp.AuthConfig{
		APITokenProvider: func() string { return boot.APIToken },
		Superuser:        boot.Superuser,
		KeyStore:         api.NewDBMCPKeyStore(database, boot.Superuser),
	})
	baseDeps.MCPServer = mcp.NewServer(mcpAuth, api.NewMCPBackend(baseDeps))
	if pluginMgr != nil {
		pluginMgr.SetLifecycleListener(func(_, _ string) {
			if baseDeps.MCPServer != nil {
				baseDeps.MCPServer.NotifyToolsListChanged()
			}
		})
	}

	apiServer := api.NewServer(baseDeps)
	// 通知渠道与代理/元数据配置保存后同步原子刷新驱动，彻底消除刚点保存立刻推消息或点自检命中旧客户端的竞态
	apiServer.SetOnConfigSaved(func(c context.Context, key string) {
		switch key {
		case "Notifications", "NotificationSwitchs":
			tgCli := reloadNotifiersLocked(c)
			apiServer.SetTelegramClient(tgCli)
		case "PROXY_HOST", "Env:PROXY_HOST":
			tgCli := reloadNotifiersLocked(c)
			apiServer.SetTelegramClient(tgCli)
			reloadMetadataLocked(c)
		case "TMDB_API_KEY", "Env:TMDB_API_KEY", "TMDB_API_DOMAIN", "Env:TMDB_API_DOMAIN",
			"TMDB_IMAGE_DOMAIN", "Env:TMDB_IMAGE_DOMAIN", "TVDB_V4_API_KEY", "Env:TVDB_V4_API_KEY":
			reloadMetadataLocked(c)
		case "LOG_MAX_FILE_SIZE", "Env:LOG_MAX_FILE_SIZE":
			applyLogRotateSizeFromConfig(c, cfgMgr, logMgr)
		case "COOKIECLOUD_INTERVAL", "Env:COOKIECLOUD_INTERVAL":
			applyBuiltinIntervalOverrideHot(c, cfgMgr, database, sched, scheduler.JobCookieCloud, "COOKIECLOUD_INTERVAL", "", "")
		case "SUBSCRIBE_RSS_INTERVAL", "Env:SUBSCRIBE_RSS_INTERVAL":
			applyBuiltinIntervalOverrideHot(c, cfgMgr, database, sched, scheduler.JobSubscribeRefresh, "SUBSCRIBE_RSS_INTERVAL", "subscribe_rss_schedule", "subscribe_rss_interval")
		case "SUBSCRIBE_SEARCH_INTERVAL", "Env:SUBSCRIBE_SEARCH_INTERVAL":
			applyBuiltinIntervalOverrideHot(c, cfgMgr, database, sched, scheduler.JobSubscribeSearch, "SUBSCRIBE_SEARCH_INTERVAL", "subscribe_search_schedule", "subscribe_search_interval")
		}
	})

	// 18. 绑定业务事件自动推送（订阅新增/完成、整理完成/失败、下载开始）、115 LifeEvent 增量 STRM 同步与配置变更零重启热更新监听
	var eventUnsubs []func()
	eventUnsubs = append(eventUnsubs, wfTriggerUnsub)
	eventUnsubs = append(eventUnsubs, bindNotificationEvents(bus, database, notifier, catMatcher, transferChain))
	eventUnsubs = append(eventUnsubs, bindCloudLifeEventToStrm(bus, database, defaultStrmRoot, defaultRedirectBaseURL, strmWriter, cloud115Log))
	eventUnsubs = append(eventUnsubs, bindConfigHotReload(
		bus,
		database,
		cfgMgr,
		dlMgr,
		msMgr,
		notifier,
		filterEngine,
		lexEngine,
		tmdbCli,
		tvdbCli,
		transferChain,
		strmWriter,
		strmAuditor,
		treeSync,
		webhookProc,
		apiServer,
		defaultMediaRoot,
		defaultStrmRoot,
		defaultRedirectBaseURL,
		sysLog,
		reloadNotifiersLocked,
		reloadMetadataLocked,
	))

	return &App{
		Bootstrap:      boot,
		Config:         cfgMgr,
		DB:             database,
		Logs:           logMgr,
		Cache:          lruCache,
		Bus:            bus,
		Auth:           authSvc,
		APIServer:      apiServer,
		Scheduler:      sched,
		Cloud115:       cloudClient,
		StrmWriter:     strmWriter,
		PluginMgr:      pluginMgr,
		Notifier:       notifier,
		TGHandler:      tgHandler,
		Downloader:     dlMgr,
		MediaServer:    msMgr,
		TMDBClient:     tmdbCli,
		MetaAggregator: metaAgg,
		TransferChain:  transferChain,
		SubscribeChain: subChain,
		SubscribeRepo:  subRepo,
		NeoWarpCtrl:    neoWarpCtrl,
		SubUnbind:      subUnbind,
		EventUnsubs:    eventUnsubs,
	}, nil
}

// ShutdownStepsFor 构造严格遵循计划第 12 章的 6 步确定性优雅停机计划。
func (a *App) ShutdownStepsFor(httpServer *http.Server) ShutdownSteps {
	return ShutdownSteps{
		DrainHTTP: func(ctx context.Context) error {
			var err1, err2 error
			if httpServer != nil {
				err1 = httpServer.Shutdown(ctx)
			}
			if a.NeoWarpCtrl != nil {
				err2 = a.NeoWarpCtrl.Stop(ctx)
			}
			if err1 != nil {
				return err1
			}
			return err2
		},
		StopScheduler: func(ctx context.Context) error {
			if a.Scheduler != nil {
				return a.Scheduler.Stop(ctx)
			}
			return nil
		},
		Save115Resume: func(ctx context.Context) error {
			if a.TransferChain != nil {
				a.TransferChain.Close()
			}
			if a.Cloud115 != nil {
				resumes := a.Cloud115.SnapshotPendingResumes()
				if len(resumes) > 0 && a.DB != nil {
					_ = a.DB.SetConfig(ctx, "Cloud115PendingResumes", resumes)
				}
				a.Cloud115.Close()
			}
			return nil
		},
		ReapPlugins: func(ctx context.Context) error {
			if a.PluginMgr != nil {
				return a.PluginMgr.Shutdown(ctx)
			}
			return nil
		},
		DrainLogsAndBus: func(ctx context.Context) error {
			for _, unsub := range a.EventUnsubs {
				if unsub != nil {
					unsub()
				}
			}
			if a.SubUnbind != nil {
				a.SubUnbind()
			}
			if a.MediaServer != nil {
				_ = a.MediaServer.Close(ctx)
			}
			if a.Notifier != nil {
				_ = a.Notifier.Close(ctx)
			}
			if a.Bus != nil {
				a.Bus.Close()
			}
			if a.Logs != nil {
				return a.Logs.Close(ctx)
			}
			return nil
		},
		TruncateAndClose: func(ctx context.Context) error {
			if a.DB == nil {
				return nil
			}
			return a.DB.TruncateAndClose(ctx)
		},
		OnStep: func(step int, name string, err error) {
			if err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "[mp-neo] 停机步骤 %d (%s) 警告: %v\n", step, name, err)
			}
		},
	}
}

func registerBuiltinSchedulerJobs(
	sched *scheduler.Scheduler,
	siteChain *chain.SiteChain,
	subChain *chain.SubscribeChain,
	subRepo *chain.DBSubscribeRepository,
	mediaChain *chain.MediaChain,
	msMgr *mediaserver.Manager,
	treeSync *cloud115.TreeSynchronizer,
	strmWriter *strm.Writer,
	auditor *strm.Auditor,
	strmProber *strm.MediaInfoProber,
	cloudClient *cloud115.Client,
	transferChain *chain.TransferChain,
	defaultMediaRoot, defaultStrmRoot, defaultRedirectBaseURL string,
	cfgMgr *config.Manager,
	lruCache cache.Store,
	bus *eventbus.Bus,
	lexEngine *metainfo.Engine,
	database *db.DB,
	tfDeps transferJobDeps,
	cloudLog *slog.Logger,
	subNowFunc func() time.Time,
	newSubCooldown time.Duration,
	scheduleSearchDelay func(context.Context) error,
) {
	handlers := map[string]scheduler.JobFunc{
		scheduler.JobCookieCloud: func(ctx context.Context, _ scheduler.ProgressReporter) error {
			if siteChain == nil || cfgMgr == nil {
				return nil
			}
			host := cfgMgr.GetString(ctx, "COOKIECLOUD_HOST", "")
			uuid := cfgMgr.GetString(ctx, "COOKIECLOUD_KEY", "")
			pwd := cfgMgr.GetString(ctx, "COOKIECLOUD_PASSWORD", "")
			if host == "" || uuid == "" {
				scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
					Changed: false,
					Summary: "未配置 CookieCloud 参数，已跳过",
				})
				return nil
			}
			onlyOnInvalid := true
			if rawSN, ok, _ := database.GetConfig(ctx, "SiteNetwork"); ok {
				if snMap, isMap := rawSN.(map[string]any); isMap {
					if v, has := snMap["cookiecloud_only_on_invalid"]; has {
						if b, ok2 := parseFlexBool(v); ok2 {
							onlyOnInvalid = b
						}
					}
				}
			}
			if rawFlag, ok := cfgMgr.GetRuntimeEnv(ctx, "COOKIECLOUD_ONLY_ON_INVALID"); ok && rawFlag != nil {
				if b, ok2 := parseFlexBool(rawFlag); ok2 {
					onlyOnInvalid = b
				}
			}
			var blacklist []string
			if rawBL, ok := cfgMgr.GetRuntimeEnv(ctx, "COOKIECLOUD_BLACKLIST"); ok && rawBL != nil {
				blacklist = extractStringSlice(rawBL)
			}
			rep, err := siteChain.SyncCookieCloudWithOptions(ctx, indexer.CookieCloudConfig{
				ServerURL: host, UUID: uuid, Password: pwd,
			}, chain.CookieCloudSyncOptions{
				Blacklist:     blacklist,
				OnlyOnInvalid: onlyOnInvalid,
			})
			if err != nil {
				return err
			}
			updated := len(rep.UpdatedDomains)
			cfPatched := len(rep.PatchedCFOnly)
			skipped := len(rep.SkippedHealthy)
			changed := updated > 0 || cfPatched > 0
			summary := fmt.Sprintf("检查 %d 个站点均有效，无需覆盖", skipped)
			if changed {
				summary = fmt.Sprintf("更新 %d 个站点 Cookie，补齐 CF %d 个（跳过健康 %d 个）", updated, cfPatched, skipped)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: changed,
				Summary: summary,
				Metrics: map[string]any{
					"succeeded":  updated,
					"cf_patched": cfPatched,
					"skipped":    skipped,
				},
			})
			return nil
		},
		scheduler.JobUserAuth: func(ctx context.Context, _ scheduler.ProgressReporter) error {
			if siteChain == nil {
				return nil
			}
			beforeLevel := siteChain.AuthStatus().AuthLevel
			res, err := siteChain.ReverifyAuth(ctx)
			if err != nil {
				return err
			}
			changed := !res.Success || res.AuthLevel != beforeLevel
			summary := fmt.Sprintf("站点认证状态正常（auth_level=%d）", res.AuthLevel)
			if !res.Success {
				summary = fmt.Sprintf("站点认证复验异常：%s", res.Message)
			} else if res.AuthLevel != beforeLevel {
				summary = fmt.Sprintf("站点认证级别更新：%d → %d", beforeLevel, res.AuthLevel)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: changed,
				Summary: summary,
				Metrics: map[string]any{
					"auth_level": res.AuthLevel,
					"succeeded":  res.Success,
				},
			})
			return nil
		},
		scheduler.JobSiteDataRefresh: func(ctx context.Context, _ scheduler.ProgressReporter) error {
			if siteChain == nil {
				return nil
			}
			res, err := siteChain.RefreshAllUserData(ctx, 4)
			if err != nil {
				return err
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: len(res) > 0,
				Summary: fmt.Sprintf("已刷新 %d 个站点用户数据", len(res)),
				Metrics: map[string]any{"count": len(res), "succeeded": len(res)},
			})
			return nil
		},
		scheduler.JobSubscribeRefresh: func(ctx context.Context, report scheduler.ProgressReporter) error {
			if subChain == nil {
				return nil
			}
			// 1. 巡检回收停滞 0 进度死种并拉黑换源
			reaped, reapErr := subChain.ReapStalledDownloads(ctx)
			// 2. 按活跃非暂停订阅实际用到的站点并集抓取 RSS（对齐老 Neo，避免无订阅站点空刷 429）
			var (
				activeSubs int
				rssFetched int
				dispatched int
			)
			rssDisabled := isSubscribeRSSDisabled(ctx, cfgMgr, database)
			if siteChain != nil && subRepo != nil && !rssDisabled {
				subs, err := subRepo.ListActiveSubscribes(ctx)
				if err == nil {
					activeSubs = len(subs)
				}
				if err == nil && len(subs) > 0 {
					rssSiteIDs, explicitEmpty := loadRssSiteIDsFromDB(ctx, database, siteChain)
					if !explicitEmpty || len(rssSiteIDs) > 0 {
						targetSiteIDs, hasActive := chain.CollectSubscribedRSSSiteIDs(subs, rssSiteIDs)
						if hasActive {
							if report != nil {
								report(30, "正在抓取订阅站点 RSS 增量源", nil)
							}
							torrents, ferr := siteChain.FetchRSSFeeds(ctx, targetSiteIDs, 4)
							if ferr == nil && len(torrents) > 0 {
								rssFetched = len(torrents)
								if report != nil {
									report(70, fmt.Sprintf("正在匹配 %d 条 RSS 种子", len(torrents)), nil)
								}
								if matched, perr := subChain.ProcessRSSBatch(ctx, torrents); perr == nil {
									dispatched = matched
								}
							}
						}
					}
				}
			}
			changed := len(reaped) > 0 || dispatched > 0
			summary := fmt.Sprintf("扫描 %d 个订阅 / %d 条 RSS，无新增命中", activeSubs, rssFetched)
			if changed {
				summary = fmt.Sprintf("RSS 推送 %d 个，回收死种 %d 个（抓源 %d 条）", dispatched, len(reaped), rssFetched)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: changed,
				Summary: summary,
				Metrics: map[string]any{
					"active_subs": activeSubs,
					"rss_count":   rssFetched,
					"selected":    dispatched,
					"reaped":      len(reaped),
				},
			})
			return reapErr
		},
		scheduler.JobSubscribeSearch: func(ctx context.Context, report scheduler.ProgressReporter) error {
			if subChain == nil || subRepo == nil {
				return nil
			}
			// 检查是否已关闭定时补搜（SUBSCRIBE_SEARCH_INTERVAL == 0 / "off" 或 FilterSubscribeStrategy.subscribe_search_schedule == false）
			if isSubscribeSearchDisabled(ctx, cfgMgr, database) {
				scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
					Changed: false,
					Summary: "已关闭订阅定时补搜，跳过本次执行",
				})
				return nil
			}
			subs, err := subRepo.ListActiveSubscribes(ctx)
			if err != nil {
				return err
			}
			eligible := make([]*chain.SubscribeRecord, 0, len(subs))
			for _, sub := range subs {
				// 遍历 Running('R') 与完结洗版待机 Hold('H')，统一走纯定时补搜（trigger="schedule"）
				if sub.State == chain.SubscribeStateRunning || sub.State == chain.SubscribeStateHold {
					eligible = append(eligible, sub)
				}
			}
			var (
				checked  int
				selected int
				found    int
			)
			if scheduleSearchDelay != nil {
				// 显式注入自定义延迟（如单测）时保持串行按序执行
				for i, sub := range eligible {
					if i > 0 {
						if derr := scheduleSearchDelay(ctx); derr != nil {
							return derr
						}
					}
					checked++
					if round, rerr := subChain.ExecuteSubscribeSearch(ctx, sub.ID, "schedule", nil); rerr == nil && round != nil {
						found += round.TotalFound
						selected += round.SelectedCount
					}
					if report != nil && len(eligible) > 0 {
						report(float64(i+1)*100/float64(len(eligible)), fmt.Sprintf("已补搜 %d/%d 个订阅", i+1, len(eligible)), nil)
					}
				}
			} else if len(eligible) > 0 {
				// 生产默认：4 路有界并发 Worker 池 + Per-Site 信号量精准按站点限流（72 订阅补搜从 765s-2929s 压降至 ~15-35s）
				workers := 4
				if len(eligible) < workers {
					workers = len(eligible)
				}
				jobs := make(chan *chain.SubscribeRecord, len(eligible))
				for _, sub := range eligible {
					jobs <- sub
				}
				close(jobs)

				var (
					wg      sync.WaitGroup
					resMu   sync.Mutex
					doneCnt int
				)
				for w := 0; w < workers; w++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for sub := range jobs {
							if ctx.Err() != nil {
								return
							}
							round, rerr := subChain.ExecuteSubscribeSearch(ctx, sub.ID, "schedule", nil)
							resMu.Lock()
							checked++
							doneCnt++
							curDone := doneCnt
							if rerr == nil && round != nil {
								found += round.TotalFound
								selected += round.SelectedCount
							}
							resMu.Unlock()
							if report != nil {
								report(float64(curDone)*100/float64(len(eligible)), fmt.Sprintf("已补搜 %d/%d 个订阅", curDone, len(eligible)), nil)
							}
						}
					}()
				}
				wg.Wait()
				if ctx.Err() != nil {
					return ctx.Err()
				}
			}
			summary := fmt.Sprintf("巡检 %d 个订阅，无新增推送", checked)
			if selected > 0 {
				summary = fmt.Sprintf("巡检 %d 个订阅，命中并推送 %d 个下载任务", checked, selected)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: selected > 0,
				Summary: summary,
				Metrics: map[string]any{"checked": checked, "found": found, "selected": selected},
			})
			return nil
		},
		scheduler.JobNewSubscribeSearch: func(ctx context.Context, _ scheduler.ProgressReporter) error {
			if subChain == nil || subRepo == nil {
				return nil
			}
			subs, err := subRepo.ListActiveSubscribes(ctx)
			if err != nil {
				return err
			}
			now := subNowFunc()
			var newCount, delayedCount, selected, found int
			for _, sub := range subs {
				if sub.State != chain.SubscribeStateNew {
					continue
				}
				// 新建订阅 1 分钟编辑冷静期：留出修改规则/站点/起播集时间，避免误下
				if chain.ShouldDelayNewSubscribe(sub, now, newSubCooldown) {
					delayedCount++
					continue
				}
				newCount++
				if round, rerr := subChain.ExecuteSubscribeSearch(ctx, sub.ID, "new_sub", nil); rerr == nil && round != nil {
					found += round.TotalFound
					selected += round.SelectedCount
				}
			}
			summary := "无待首搜的新建订阅"
			if newCount > 0 {
				summary = fmt.Sprintf("首搜 %d 个新建订阅，命中 %d 条，推送 %d 个任务", newCount, found, selected)
			} else if delayedCount > 0 {
				summary = fmt.Sprintf("%d 个新建订阅处于 1 分钟编辑冷静期，下轮首搜", delayedCount)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: newCount > 0,
				Summary: summary,
				Metrics: map[string]any{"count": newCount, "delayed": delayedCount, "found": found, "selected": selected},
			})
			return nil
		},
		scheduler.JobSubscribeTMDB: func(ctx context.Context, report scheduler.ProgressReporter) error {
			if subRepo == nil || mediaChain == nil {
				return nil
			}
			// 1. 先同步 Emby/Jellyfin 媒体服务器最新全库条目与季集至 mediaserveritem，确保库快照持续鲜活
			msSynced := syncAllMediaServersToDB(ctx, msMgr, database, nil)
			// 2. 将全部活跃订阅与媒体库对齐（扣减库里已有集数，自动归档已完整入库的非洗版订阅）
			libUpdated, libArchived := 0, 0
			if subChain != nil {
				libUpdated, libArchived = subChain.SyncActiveSubscribesWithLibrary(ctx)
			}
			subs, err := subRepo.ListActiveSubscribes(ctx)
			if err != nil {
				return err
			}
			synced := 0
			for i, sub := range subs {
				if sub.TMDBID > 0 {
					epGroup := ""
					if sub.EpisodeGroup != nil {
						epGroup = *sub.EpisodeGroup
					}
					if _, derr := mediaChain.GetEpisodeAirDates(ctx, sub.TMDBID, sub.BangumiID, sub.Season, epGroup); derr == nil {
						synced++
					}
				}
				if report != nil && len(subs) > 0 {
					report(float64(i+1)*100/float64(len(subs)), "同步订阅 TMDB 播出日历与媒体库缺集", nil)
				}
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: synced > 0 || msSynced > 0 || libUpdated > 0 || libArchived > 0,
				Summary: fmt.Sprintf("同步媒体库 %d 条、对齐订阅缺集 %d 个（自动完结 %d 个）、更新播出日历 %d 个", msSynced, libUpdated, libArchived, synced),
				Metrics: map[string]any{"count": synced, "mediaserver_synced": msSynced, "library_updated": libUpdated, "library_archived": libArchived},
			})
			return nil
		},
		scheduler.JobWordsSync: func(ctx context.Context, report scheduler.ProgressReporter) error {
			updatedSources, totalWords := 0, 0
			if database != nil {
				updatedSources, totalWords = syncRemoteWordsSources(ctx, database, report)
			}
			if lexEngine != nil && database != nil && updatedSources > 0 {
				lexEngine.UpdateOptions(api.LoadNeoLexOptions(ctx, database))
			}
			if bus != nil && updatedSources > 0 {
				bus.Publish(ctx, domain.EventType("words.sync"), map[string]any{
					"key":    "WordsSyncSources",
					"source": "scheduler.words_sync",
				})
			}
			summary := "无启用远程词表需更新"
			if updatedSources > 0 {
				summary = fmt.Sprintf("已同步 %d 个远程词表（共 %d 条）", updatedSources, totalWords)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: updatedSources > 0,
				Summary: summary,
				Metrics: map[string]any{"succeeded": updatedSources, "count": totalWords},
			})
			return nil
		},
		scheduler.JobTransfer: func(ctx context.Context, report scheduler.ProgressReporter) error {
			return runTransferJob(ctx, tfDeps, report)
		},
		scheduler.JobStrmAuditAndLifeSync: func(ctx context.Context, _ scheduler.ProgressReporter) error {
			hasCreds, hasU115Storage := check115AuditAvailability(ctx, database, cloudClient)
			if !hasCreds {
				summary := "未配置 115 存储，已安静跳过本次 STRM 与目录树巡检"
				if hasU115Storage {
					summary = "115 存储未登录或缺少有效凭证，已安静跳过本次云盘巡检"
				}
				scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
					Changed: false,
					Summary: summary,
				})
				return nil
			}
			localRoot := resolveLocalLibraryRoot(ctx, database, defaultMediaRoot)
			applyStrmRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL, localRoot, strmWriter, auditor, treeSync, transferChain)

			var syncChanges, healedCIDs, totalStrm, deadLinks, cleaned, miProbed, miFailed int
			if treeSync != nil {
				if res, serr := treeSync.SyncIncremental(ctx); serr == nil && res != nil {
					syncChanges = len(res.Changes)
					healedCIDs = len(res.HealedCID)
				}
			}
			// P2 低优云端 MediaInfo 后台补全（受 CloudGuard 冷却保护，每轮最多探测 20 条 pending）
			miProbed, miFailed = runPendingMediaInfoBackfill(ctx, database, strmProber, cloudClient, 20, cloudLog)
			if auditor != nil {
				if rep, aerr := auditor.Run(ctx, true); aerr == nil && rep != nil {
					totalStrm = rep.TotalStrm
					deadLinks = rep.TotalDead
					cleaned = rep.TotalClean
				}
			}
			changed := syncChanges > 0 || healedCIDs > 0 || deadLinks > 0 || cleaned > 0 || miProbed > 0
			summary := fmt.Sprintf("云盘 0 变更，STRM 健康（共 %d 条）", totalStrm)
			if changed {
				summary = fmt.Sprintf("云盘变更 %d 项，补全 MediaInfo %d 条，STRM 死链 %d 条 / 清理 %d 条（共 %d 条）",
					syncChanges, miProbed, deadLinks, cleaned, totalStrm)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: changed,
				Summary: summary,
				Metrics: map[string]any{
					"count":      syncChanges,
					"healed":     healedCIDs,
					"mi_probed":  miProbed,
					"mi_failed":  miFailed,
					"dead":       deadLinks,
					"cleaned":    cleaned,
					"total_strm": totalStrm,
				},
			})
			return nil
		},
		scheduler.JobDataCleanup: func(ctx context.Context, _ scheduler.ProgressReporter) error {
			if lruCache != nil {
				lruCache.DeleteByPrefix("temp:")
			}
			var msgDeleted, dlDeleted, trDeleted int64
			if cfgMgr != nil && database != nil && cfgMgr.GetBool(ctx, "DATA_CLEANUP_ENABLE", false) {
				msgDays := readRuntimeIntConfig(ctx, cfgMgr, "DATA_CLEANUP_MESSAGE_DAYS", 90)
				dlDays := readRuntimeIntConfig(ctx, cfgMgr, "DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS", 180)
				trDays := readRuntimeIntConfig(ctx, cfgMgr, "DATA_CLEANUP_TRANSFER_HISTORY_DAYS", 1095)
				now := time.Now()
				if msgDays > 0 {
					cutoff := now.AddDate(0, 0, -msgDays).Format("2006-01-02 15:04:05")
					if res, err := database.Exec(ctx, `DELETE FROM message WHERE reg_time IS NOT NULL AND reg_time <> '' AND reg_time < ?`, cutoff); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							msgDeleted = n
						}
					}
				}
				if dlDays > 0 {
					cutoff := now.AddDate(0, 0, -dlDays).Format("2006-01-02 15:04:05")
					if res, err := database.Exec(ctx, `DELETE FROM downloadhistory WHERE date IS NOT NULL AND date <> '' AND date < ?`, cutoff); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							dlDeleted = n
						}
					}
				}
				if trDays > 0 {
					cutoff := now.AddDate(0, 0, -trDays).Format("2006-01-02 15:04:05")
					if res, err := database.Exec(ctx, `DELETE FROM transferhistory WHERE date IS NOT NULL AND date <> '' AND date < ?`, cutoff); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							trDeleted = n
						}
					}
				}
			}
			totalDeleted := msgDeleted + dlDeleted + trDeleted
			summary := "已完成临时前缀缓存清理"
			if totalDeleted > 0 {
				summary = fmt.Sprintf("已清理过期记录 %d 条（消息 %d / 下载 %d / 整理 %d）", totalDeleted, msgDeleted, dlDeleted, trDeleted)
			}
			scheduler.SetJobOutcome(ctx, scheduler.JobOutcome{
				Changed: totalDeleted > 0,
				Summary: summary,
				Metrics: map[string]any{
					"messages":  msgDeleted,
					"downloads": dlDeleted,
					"transfers": trDeleted,
				},
			})
			return nil
		},
	}
	overrides := make(map[string]scheduler.BuiltinOverride)
	if cfg, disabled, mins := resolveBuiltinIntervalSetting(context.Background(), cfgMgr, database, "SUBSCRIBE_RSS_INTERVAL", "subscribe_rss_schedule", "subscribe_rss_interval"); cfg {
		if disabled {
			overrides[scheduler.JobSubscribeRefresh] = scheduler.BuiltinOverride{Disabled: true}
		} else if mins > 0 {
			if trig, err := scheduler.NewIntervalTrigger(time.Duration(mins)*time.Minute, 0); err == nil {
				overrides[scheduler.JobSubscribeRefresh] = scheduler.BuiltinOverride{Trigger: trig}
			}
		}
	}
	if cfg, disabled, mins := resolveBuiltinIntervalSetting(context.Background(), cfgMgr, database, "SUBSCRIBE_SEARCH_INTERVAL", "subscribe_search_schedule", "subscribe_search_interval"); cfg {
		if disabled {
			overrides[scheduler.JobSubscribeSearch] = scheduler.BuiltinOverride{Disabled: true}
		} else if mins > 0 {
			if trig, err := scheduler.NewIntervalTrigger(time.Duration(mins)*time.Minute, 0); err == nil {
				overrides[scheduler.JobSubscribeSearch] = scheduler.BuiltinOverride{Trigger: trig}
			}
		}
	}
	if cfg, disabled, mins := resolveBuiltinIntervalSetting(context.Background(), cfgMgr, database, "COOKIECLOUD_INTERVAL", "", ""); cfg {
		if disabled {
			overrides[scheduler.JobCookieCloud] = scheduler.BuiltinOverride{Disabled: true}
		} else if mins > 0 {
			if mins < 5 {
				mins = 5
			}
			if trig, err := scheduler.NewIntervalTrigger(time.Duration(mins)*time.Minute, 0); err == nil {
				overrides[scheduler.JobCookieCloud] = scheduler.BuiltinOverride{Trigger: trig}
			}
		}
	}
	_ = sched.RegisterBuiltins(handlers, overrides)
}

// applyLogRotateSizeFromConfig 读取 LOG_MAX_FILE_SIZE（MB）并热应用到 NeoLog 管理器。
func applyLogRotateSizeFromConfig(ctx context.Context, cfgMgr *config.Manager, logMgr *logging.Manager) {
	if cfgMgr == nil || logMgr == nil {
		return
	}
	raw, ok := cfgMgr.GetRuntimeEnv(ctx, "LOG_MAX_FILE_SIZE")
	if !ok || raw == nil {
		return
	}
	var mb int64
	switch v := raw.(type) {
	case int:
		mb = int64(v)
	case int64:
		mb = v
	case float64:
		mb = int64(v)
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			mb = n
		}
	}
	if mb > 0 {
		logMgr.SetRotateMaxBytes(mb * 1024 * 1024)
	}
}

// applyBuiltinIntervalOverrideHot 根据运行期间隔配置热更新调度器中对应内置任务的触发器。
func applyBuiltinIntervalOverrideHot(
	ctx context.Context,
	cfgMgr *config.Manager,
	database *db.DB,
	sched *scheduler.Scheduler,
	jobID, envKey, strategyScheduleKey, strategyIntervalKey string,
) {
	if sched == nil {
		return
	}
	cfg, disabled, mins := resolveBuiltinIntervalSetting(ctx, cfgMgr, database, envKey, strategyScheduleKey, strategyIntervalKey)
	if !cfg {
		return
	}
	if disabled {
		sched.UpdateJobTrigger(jobID, nil)
		return
	}
	if mins > 0 {
		if jobID == scheduler.JobCookieCloud && mins < 5 {
			mins = 5
		}
		if trig, err := scheduler.NewIntervalTrigger(time.Duration(mins)*time.Minute, 0); err == nil {
			sched.UpdateJobTrigger(jobID, trig)
		}
	}
}

func hasEnabledU115Storage(ctx context.Context, database *db.DB) bool {
	if database == nil {
		return false
	}
	raw, ok, err := database.GetConfig(ctx, "Storages")
	if err != nil || !ok || raw == nil {
		return false
	}
	arr, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if enRaw, has := m["enabled"]; has {
			if b, ok := parseFlexBool(enRaw); ok && !b {
				continue
			}
		}
		tp := strings.ToLower(strings.TrimSpace(firstMapString(m, "type")))
		if tp == "u115" || tp == "115" {
			return true
		}
	}
	return false
}

func check115AuditAvailability(ctx context.Context, database *db.DB, cloudClient *cloud115.Client) (hasCreds bool, hasStorage bool) {
	hasStorage = hasEnabledU115Storage(ctx, database)
	if cloudClient == nil {
		return false, hasStorage
	}
	if cloudClient.HasOpenAPIChannel() || cloudClient.HasCookieChannel() {
		return true, hasStorage
	}
	if hasStorage && database != nil {
		api.LoadCloud115CredentialsFromDB(ctx, database, cloudClient)
		if cloudClient.HasOpenAPIChannel() || cloudClient.HasCookieChannel() {
			return true, true
		}
	}
	return false, hasStorage
}

func parsePositiveSiteIDs(raw any) []int64 {
	var ids []int64
	switch arr := raw.(type) {
	case []any:
		for _, it := range arr {
			switch v := it.(type) {
			case float64:
				if v > 0 {
					ids = append(ids, int64(v))
				}
			case int:
				if v > 0 {
					ids = append(ids, int64(v))
				}
			case int64:
				if v > 0 {
					ids = append(ids, v)
				}
			case string:
				if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
					ids = append(ids, n)
				}
			}
		}
	case []int64:
		for _, id := range arr {
			if id > 0 {
				ids = append(ids, id)
			}
		}
	case string:
		for _, part := range strings.Split(arr, ",") {
			if n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
	}
	return ids
}

func loadSubscribeCategoryRulesFromDB(ctx context.Context, database *db.DB) []chain.SubscribeCategoryRule {
	if database == nil {
		return nil
	}
	raw, ok, _ := database.GetConfig(ctx, "SubscribeCategoryRules")
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var rules []chain.SubscribeCategoryRule
	if err := json.Unmarshal(b, &rules); err != nil {
		return nil
	}
	return rules
}

func loadSubscribeDownloadBackfillFromDB(ctx context.Context, database *db.DB) []string {
	if database == nil {
		return nil
	}
	raw, ok, _ := database.GetConfig(ctx, "SubscribeDownloadBackfill")
	if !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	seen := make(map[string]struct{}, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			continue
		}
		f := strings.TrimSpace(s)
		if !chain.IsValidSubscribeBackfillField(f) {
			continue
		}
		if _, exists := seen[f]; exists {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

func loadRssSiteIDsFromDB(ctx context.Context, database *db.DB, siteChain *chain.SiteChain) ([]int64, bool) {
	if database == nil {
		return nil, false
	}
	raw, ok, _ := database.GetConfig(ctx, "RssSites")
	if !ok || raw == nil {
		return nil, false
	}
	ids := parsePositiveSiteIDs(raw)
	if len(ids) == 0 {
		// 显式保存了空列表 []，应跳过 RSS 抓取而非回退扫描全部站点
		return nil, true
	}
	if siteChain != nil {
		if resolved, rerr := siteChain.ResolveActiveSites(ctx, ids); rerr == nil && len(resolved) > 0 {
			return ids, true
		}
		return nil, true
	}
	return ids, true
}

func loadIndexerSiteIDsFromDB(ctx context.Context, database *db.DB, siteChain *chain.SiteChain) []int64 {
	if database == nil {
		return nil
	}
	raw, ok, _ := database.GetConfig(ctx, "IndexerSites")
	if !ok || raw == nil {
		return nil
	}
	ids := parsePositiveSiteIDs(raw)
	if len(ids) == 0 {
		return nil
	}
	if siteChain != nil {
		if resolved, rerr := siteChain.ResolveActiveSites(ctx, ids); rerr == nil && len(resolved) > 0 {
			return ids
		}
		return nil
	}
	return ids
}

func loadDownloadersFromDB(ctx context.Context, database *db.DB, mgr *downloader.MultiManager, sysLog interface{ WarnContext(context.Context, string, ...any) }) {
	if database == nil || mgr == nil {
		return
	}
	activeNames := make(map[string]struct{})
	raw, ok, err := database.GetConfig(ctx, "Downloaders")
	if err == nil && ok && raw != nil {
		if arr, ok := raw.([]any); ok {
			for _, it := range arr {
				m, ok := it.(map[string]any)
				if !ok {
					continue
				}
				if enabled, ok := m["enabled"].(bool); ok && !enabled {
					continue
				}
				name, _ := m["name"].(string)
				name = strings.TrimSpace(name)
				tp, _ := m["type"].(string)
				cfgMap, _ := m["config"].(map[string]any)
				if cfgMap == nil {
					cfgMap = m
				}
				if name == "" || tp == "" {
					continue
				}
				host := firstMapString(cfgMap, "host", "base_url")
				if host == "" {
					continue
				}
				user := firstMapString(cfgMap, "username", "user")
				pwd := firstMapString(cfgMap, "password")
				apiKey := firstMapString(cfgMap, "apikey", "api_key", "token")
				if apiKey == "" {
					apiKey = firstMapString(m, "apikey", "api_key")
				}
				isDef, _ := m["default"].(bool)
				btDef, _ := m["bt_default"].(bool)
				if !btDef {
					btDef, _ = cfgMap["bt_default"].(bool)
				}
				btSavePath := firstMapString(m, "bt_save_path")
				if btSavePath == "" {
					btSavePath = firstMapString(cfgMap, "bt_save_path")
				}
				renamePartial, _ := cfgMap["incomplete_files_ext"].(bool)
				sequential, _ := cfgMap["sequential"].(bool)
				savePath := firstMapString(cfgMap, "save_path")
				category := firstMapString(cfgMap, "category")
				mappings := parseDownloaderPathMappings(m["path_mapping"])
				if len(mappings) == 0 {
					mappings = parseDownloaderPathMappings(cfgMap["path_mapping"])
				}
				if len(mappings) == 0 {
					mappings = parseDownloaderPathMappings(cfgMap["path_mappings"])
				}
				excludeTags := parseStringListAny(cfgMap["transfer_exclude_tags"])
				if len(excludeTags) == 0 {
					excludeTags = parseStringListAny(m["transfer_exclude_tags"])
				}
				if _, err := mgr.Register(downloader.InstanceConfig{
					Name:                name,
					Type:                tp,
					Host:                host,
					Username:            user,
					Password:            pwd,
					APIKey:              apiKey,
					Default:             isDef,
					BTDefault:           btDef,
					BTSavePath:          btSavePath,
					Enabled:             true,
					SavePath:            savePath,
					Category:            category,
					PathMappings:        mappings,
					TransferExcludeTags: excludeTags,
					RenamePartialFiles:  renamePartial,
					Sequential:          sequential,
				}); err != nil {
					if sysLog != nil {
						sysLog.WarnContext(ctx, "注册下载器实例跳过", "name", name, "type", tp, "error", err.Error())
					}
					continue
				}
				activeNames[name] = struct{}{}
			}
		}
	}
	// 热重载安全清理：卸载已删除或已禁用的旧下载器实例
	for _, oldName := range mgr.ListNames() {
		if _, keep := activeNames[oldName]; !keep {
			mgr.Unregister(oldName)
		}
	}
}

// loadDownloaderTagPoliciesFromDB 加载并同步 TORRENT_TAG（默认 MOVIEPILOT）与全局 TransferExcludeTags 至 MultiManager：
// - 若系统设置或环境变量从未显式配置 TORRENT_TAG，默认启用 MOVIEPILOT 标签隔离（兼容大小写），防止混用下载器时误整理其他系统任务；
// - 若用户显式将 TORRENT_TAG 置为空字符串 ""，则关闭标签隔离允许整理全部任务。
func loadDownloaderTagPoliciesFromDB(
	ctx context.Context,
	database *db.DB,
	_ *config.Manager,
	mgr *downloader.MultiManager,
	_ interface{ WarnContext(context.Context, string, ...any) },
) {
	if mgr == nil {
		return
	}
	var (
		tagConfigured bool
		rawTorrentTag string
	)
	if database != nil {
		for _, k := range []string{"Env:TORRENT_TAG", "TORRENT_TAG"} {
			if val, ok, err := database.GetConfig(ctx, k); err == nil && ok {
				tagConfigured = true
				switch x := val.(type) {
				case string:
					rawTorrentTag = strings.TrimSpace(x)
				case []any:
					rawTorrentTag = strings.Join(parseStringListAny(x), ",")
				default:
					if val != nil {
						rawTorrentTag = strings.TrimSpace(fmt.Sprint(val))
					}
				}
				break
			}
		}
	}
	if !tagConfigured {
		if envVal, envOK := os.LookupEnv("TORRENT_TAG"); envOK {
			tagConfigured = true
			rawTorrentTag = strings.TrimSpace(envVal)
		}
	}
	if !tagConfigured {
		mgr.SetRequiredTags([]string{downloader.DefaultTorrentTag})
	} else {
		mgr.SetRequiredTags(downloader.NormalizeTags([]string{rawTorrentTag}))
	}

	var globalExclude []string
	if database != nil {
		for _, k := range []string{"TransferExcludeTags", "Env:TRANSFER_EXCLUDE_TAGS", "TRANSFER_EXCLUDE_TAGS"} {
			if val, ok, err := database.GetConfig(ctx, k); err == nil && ok && val != nil {
				globalExclude = append(globalExclude, parseStringListAny(val)...)
			}
		}
	}
	if envEx := strings.TrimSpace(os.Getenv("TRANSFER_EXCLUDE_TAGS")); envEx != "" {
		globalExclude = append(globalExclude, downloader.NormalizeTags([]string{envEx})...)
	}
	mgr.SetGlobalExcludeTags(globalExclude)
}

func loadMediaServersFromDB(ctx context.Context, database *db.DB, mgr *mediaserver.Manager, sysLog interface{ WarnContext(context.Context, string, ...any) }) {
	if database == nil || mgr == nil {
		return
	}
	// 读取 SyncDeleteConfig + StrmPolicyConfig 构造默认 STRM 本地 -> 媒体服路径映射兜底
	var fallbackMappings []mediaserver.PathMapping
	if rawSD, ok, _ := database.GetConfig(ctx, api.SyncDeleteConfigKey); ok {
		if sdMap, isMap := rawSD.(map[string]any); isMap {
			embyPrefix := strings.TrimRight(strings.TrimSpace(firstMapString(sdMap, "emby_path_prefix")), "/")
			if embyPrefix != "" {
				localStrm := ""
				if rawSP, spOK, _ := database.GetConfig(ctx, "StrmPolicyConfig"); spOK {
					if spMap, isSP := rawSP.(map[string]any); isSP {
						localStrm = strings.TrimRight(strings.TrimSpace(firstMapString(spMap, "strm_output_dir", "local_strm_root")), "/")
					}
				}
				if localStrm != "" && localStrm != embyPrefix {
					fallbackMappings = append(fallbackMappings, mediaserver.PathMapping{
						LocalPrefix:  localStrm,
						RemotePrefix: embyPrefix,
					})
				}
			}
		}
	}

	activeNames := make(map[string]struct{})
	raw, ok, err := database.GetConfig(ctx, "MediaServers")
	if err == nil && ok && raw != nil {
		if arr, ok := raw.([]any); ok {
			for _, it := range arr {
				m, ok := it.(map[string]any)
				if !ok {
					continue
				}
				if enabled, ok := m["enabled"].(bool); ok && !enabled {
					continue
				}
				name, _ := m["name"].(string)
				name = strings.TrimSpace(name)
				tp, _ := m["type"].(string)
				cfgMap, _ := m["config"].(map[string]any)
				if cfgMap == nil {
					cfgMap = m
				}
				if name == "" || tp == "" {
					continue
				}
				host := firstMapString(cfgMap, "host", "base_url")
				apiKey := firstMapString(cfgMap, "apikey", "api_key", "token")
				if host == "" {
					continue
				}
				playHost := firstMapString(cfgMap, "play_host", "playhost")
				if playHost == "" {
					playHost = firstMapString(m, "play_host", "playhost")
				}
				username := firstMapString(cfgMap, "username", "user")
				if username == "" {
					username = firstMapString(m, "username", "user")
				}
				syncLibs := extractStringSlice(cfgMap["sync_libraries"])
				if len(syncLibs) == 0 {
					syncLibs = extractStringSlice(m["sync_libraries"])
				}
				pathMappings := parseMediaServerPathMappings(cfgMap["path_mappings"])
				if len(pathMappings) == 0 {
					pathMappings = parseMediaServerPathMappings(m["path_mappings"])
				}
				if len(pathMappings) == 0 && len(fallbackMappings) > 0 {
					pathMappings = append(pathMappings, fallbackMappings...)
				}
				if _, err := mgr.Register(mediaserver.ServerConfig{
					Name:          name,
					Type:          strings.ToLower(tp),
					Host:          host,
					PlayHost:      playHost,
					APIKey:        apiKey,
					Username:      username,
					SyncLibraries: syncLibs,
					PathMappings:  pathMappings,
					Enabled:       true,
				}); err != nil {
					if sysLog != nil {
						sysLog.WarnContext(ctx, "注册媒体服务器实例跳过", "name", name, "type", tp, "error", err.Error())
					}
					continue
				}
				activeNames[name] = struct{}{}
			}
		}
	}
	// 热重载安全清理：卸载已删除或已禁用的旧媒体服务器实例
	for _, oldName := range mgr.ListNames() {
		if _, keep := activeNames[oldName]; !keep {
			mgr.Unregister(oldName)
		}
	}
}

// resolveTelegramAPIURL 精确解析 Telegram 自定义 API 地址：
// 当 TELEGRAM_API_URL 或 API_URL 显式存在于配置中（即使为空字符串 ""）时立即采用该值，
// 绝不回退读取遗留隐藏的 api_url / api_base_url 脏键；仅当两者均不存在时才兼容回退。
func resolveTelegramAPIURL(cfgMap map[string]any) string {
	if cfgMap == nil {
		return ""
	}
	for _, explicitKey := range []string{"TELEGRAM_API_URL", "API_URL"} {
		if raw, exists := cfgMap[explicitKey]; exists {
			if s, ok := raw.(string); ok {
				return strings.TrimSpace(s)
			}
			if raw == nil {
				return ""
			}
			return strings.TrimSpace(fmt.Sprint(raw))
		}
	}
	return firstMapString(cfgMap, "api_url", "api_base_url")
}

// resolveProxyHostFromDB 从 systemconfig 读取全局 PROXY_HOST（兼容 Env:PROXY_HOST 与 PROXY_HOST）。
func resolveProxyHostFromDB(ctx context.Context, database *db.DB) string {
	if database == nil {
		return ""
	}
	for _, k := range []string{"Env:PROXY_HOST", "PROXY_HOST"} {
		if raw, ok, err := database.GetConfig(ctx, k); err == nil && ok && raw != nil {
			if s, isStr := raw.(string); isStr {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// resolveEffectiveProxyURL 统一解析生效代理地址（配置管理器优先，兼容无 scheme 的 host:port，并支持显式置空回退环境代理）。
func resolveEffectiveProxyURL(ctx context.Context, cfgMgr *config.Manager, database *db.DB) string {
	raw := ""
	if cfgMgr != nil {
		raw = strings.TrimSpace(cfgMgr.GetString(ctx, "PROXY_HOST", ""))
	}
	if raw == "" && cfgMgr == nil {
		raw = resolveProxyHostFromDB(ctx, database)
	}
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return raw
}

func isLoopbackHostname(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0"
}

// buildMetadataHTTPClient 构造遵循系统 PROXY_HOST（回环直连防测试误伤）与环境变量 NO_PROXY 兜底的元数据 HTTP 客户端。
func buildMetadataHTTPClient(ctx context.Context, cfgMgr *config.Manager, database *db.DB, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	proxyStr := resolveEffectiveProxyURL(ctx, cfgMgr, database)
	if proxyStr != "" {
		if pu, err := url.Parse(proxyStr); err == nil && pu.Host != "" {
			tr.Proxy = func(req *http.Request) (*url.URL, error) {
				if req != nil && req.URL != nil && isLoopbackHostname(req.URL.Hostname()) {
					return nil, nil
				}
				return pu, nil
			}
			return &http.Client{Timeout: timeout, Transport: tr}
		}
	}
	tr.Proxy = http.ProxyFromEnvironment
	return &http.Client{Timeout: timeout, Transport: tr}
}

func normalizeTMDBDomainBaseURL(raw, suffix string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		trimmed = "https://" + trimmed
	}
	if suffix != "" && !strings.HasSuffix(trimmed, suffix) {
		trimmed += suffix
	}
	return trimmed
}

// applyMetadataHTTPAndDomainConfig 为全部 5 路元数据客户端统一装配 PROXY_HOST、TMDB_API_DOMAIN/TMDB_IMAGE_DOMAIN 与凭证。
func applyMetadataHTTPAndDomainConfig(
	ctx context.Context,
	cfgMgr *config.Manager,
	database *db.DB,
	tmdbCli *metadata.TMDBClient,
	tvdbCli *metadata.TVDBClient,
	doubanCli *metadata.DoubanClient,
	bangumiCli *metadata.BangumiClient,
	anilistCli *metadata.AniListClient,
) {
	cli20 := buildMetadataHTTPClient(ctx, cfgMgr, database, 20*time.Second)
	cli15 := buildMetadataHTTPClient(ctx, cfgMgr, database, 15*time.Second)

	if tmdbCli != nil {
		tmdbCli.SetHTTPClient(cli20)
		apiDomain := "api.themoviedb.org"
		imgDomain := "image.tmdb.org"
		if cfgMgr != nil {
			if k := strings.TrimSpace(cfgMgr.GetString(ctx, "TMDB_API_KEY", "")); k != "" {
				tmdbCli.SetAPIKey(k)
			} else {
				tmdbCli.SetAPIKey(defaultTMDBAPIKey)
			}
			if d := strings.TrimSpace(cfgMgr.GetString(ctx, "TMDB_API_DOMAIN", "")); d != "" {
				apiDomain = d
			}
			if d := strings.TrimSpace(cfgMgr.GetString(ctx, "TMDB_IMAGE_DOMAIN", "")); d != "" {
				imgDomain = d
			}
		}
		tmdbCli.SetDomains(
			normalizeTMDBDomainBaseURL(apiDomain, "/3"),
			normalizeTMDBDomainBaseURL(imgDomain, "/t/p/w500"),
			normalizeTMDBDomainBaseURL(imgDomain, "/t/p/original"),
		)
	}
	if tvdbCli != nil {
		tvdbCli.SetHTTPClient(cli20)
		if cfgMgr != nil {
			if k := strings.TrimSpace(cfgMgr.GetString(ctx, "TVDB_V4_API_KEY", "")); k != "" {
				tvdbCli.SetAPIKey(k)
			} else {
				tvdbCli.SetAPIKey(defaultTVDBV4APIKey)
			}
		}
	}
	if doubanCli != nil {
		doubanCli.SetHTTPClient(cli15)
	}
	if bangumiCli != nil {
		bangumiCli.SetHTTPClient(cli15)
	}
	if anilistCli != nil {
		anilistCli.SetHTTPClient(cli15)
	}
}

// buildTelegramHTTPClient 按 Telegram 接口地址构造 HTTP 客户端：
// - 自定义反代（apiURL != ""）：默认直连不走代理，避免被环境代理劫持内网反代；
// - 官方地址（apiURL == ""）：优先使用 DB 配置的 PROXY_HOST，否则兼容环境变量 http.ProxyFromEnvironment。
func buildTelegramHTTPClient(ctx context.Context, database *db.DB, apiURL string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(apiURL) != "" {
		tr.Proxy = nil
		return &http.Client{
			Timeout:   25 * time.Second,
			Transport: tr,
		}
	}
	proxyStr := resolveProxyHostFromDB(ctx, database)
	if proxyStr != "" {
		cand := proxyStr
		if !strings.Contains(cand, "://") {
			cand = "http://" + cand
		}
		if pu, err := url.Parse(cand); err == nil && pu.Host != "" {
			tr.Proxy = http.ProxyURL(pu)
			return &http.Client{
				Timeout:   25 * time.Second,
				Transport: tr,
			}
		}
	}
	tr.Proxy = http.ProxyFromEnvironment
	return &http.Client{
		Timeout:   25 * time.Second,
		Transport: tr,
	}
}

// loadGlobalDisabledSwitches 读取 NotificationSwitchs 中显式关闭的通知分类（缺省全部开启）。
func loadGlobalDisabledSwitches(ctx context.Context, database *db.DB) map[string]bool {
	disabled := make(map[string]bool)
	if database == nil {
		return disabled
	}
	raw, ok, err := database.GetConfig(ctx, "NotificationSwitchs")
	if err != nil || !ok || raw == nil {
		return disabled
	}
	arr, ok := raw.([]any)
	if !ok {
		return disabled
	}
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		tp := strings.TrimSpace(firstMapString(m, "type"))
		if tp == "" {
			continue
		}
		if enRaw, exists := m["enabled"]; exists {
			if b, ok := parseFlexBool(enRaw); ok && !b {
				disabled[tp] = true
				continue
			}
		}
		if actRaw, exists := m["action"]; exists {
			act := strings.ToLower(strings.TrimSpace(fmt.Sprint(actRaw)))
			if act == "" || act == "none" || act == "off" || act == "false" || act == "disabled" {
				disabled[tp] = true
			}
		}
	}
	return disabled
}

// loadNotifiersFromDB 从 systemconfig("Notifications") 加载全部已启用通知渠道并原子替换至 Dispatcher，
// 同时同步渠道 switchs、NotificationSwitchs 与官方直连代理，返回首个已启用 TelegramClient 供 /api/v1/webhook/telegram 使用。
func loadNotifiersFromDB(ctx context.Context, database *db.DB, dispatcher *notify.Dispatcher, sysLog interface{ WarnContext(context.Context, string, ...any) }, notifLog *slog.Logger) *notify.TelegramClient {
	if database == nil || dispatcher == nil {
		return nil
	}
	var (
		regs    []notify.ChannelRegistration
		firstTG *notify.TelegramClient
	)
	raw, ok, err := database.GetConfig(ctx, "Notifications")
	if err == nil && ok && raw != nil {
		if arr, ok := raw.([]any); ok {
			for _, it := range arr {
				m, ok := it.(map[string]any)
				if !ok {
					continue
				}
				if enabledRaw, exists := m["enabled"]; exists {
					if b, ok := parseFlexBool(enabledRaw); ok && !b {
						continue
					}
				}
				name := strings.TrimSpace(firstMapString(m, "name"))
				tp := strings.ToLower(strings.TrimSpace(firstMapString(m, "type")))
				switches := parseStringListAny(m["switchs"])
				cfgMap, _ := m["config"].(map[string]any)
				if cfgMap == nil {
					cfgMap = m
				}
				switch tp {
				case "telegram", "tg":
					tok := firstMapString(cfgMap, "TELEGRAM_TOKEN", "token", "bot_token")
					chatID := firstMapString(cfgMap, "TELEGRAM_CHAT_ID", "chat_id")
					apiURL := resolveTelegramAPIURL(cfgMap)
					webhookSecret := firstMapString(cfgMap, "TELEGRAM_WEBHOOK_SECRET", "webhook_secret")
					// 对齐老 Neo（TelegramNotificationConfig.TELEGRAM_RICH_MESSAGE 默认 True）及前端开关缺省展示：
					// 未显式配置时默认启用 Rich Message（旧网关 404/501 自动无缝熔断降级），仅显式配置 false 时关闭。
					rich := true
					if rv, exists := cfgMap["TELEGRAM_RICH_MESSAGE"]; exists && rv != nil {
						if b, ok := parseFlexBool(rv); ok {
							rich = b
						}
					} else if rv, exists := cfgMap["rich_message"]; exists && rv != nil {
						if b, ok := parseFlexBool(rv); ok {
							rich = b
						}
					}
					if tok == "" {
						continue
					}
					chName := name
					if chName == "" {
						chName = "telegram"
					}
					cli := notify.NewTelegramClient(notify.TelegramConfig{
						Name:               chName,
						BotToken:           tok,
						DefaultChatID:      chatID,
						APIBaseURL:         apiURL,
						WebhookSecret:      webhookSecret,
						RichMessageEnabled: rich,
						HTTPClient:         buildTelegramHTTPClient(ctx, database, apiURL),
						Logger:             notifLog,
					})
					regs = append(regs, notify.ChannelRegistration{
						Driver:   cli,
						Type:     "telegram",
						Switches: switches,
					})
					if firstTG == nil {
						firstTG = cli
					}

				case "wechat", "wecom":
					corpID := firstMapString(cfgMap, "WECHAT_CORPID", "corpid", "corp_id")
					appSecret := firstMapString(cfgMap, "WECHAT_APP_SECRET", "app_secret", "secret")
					agentID := parseFlexInt(cfgMap["WECHAT_APP_ID"], cfgMap["agent_id"], cfgMap["agentid"])
					proxyURL := firstMapString(cfgMap, "WECHAT_PROXY", "proxy_url", "proxy")
					toUser := firstMapString(cfgMap, "WECHAT_ADMINS", "default_to_user", "to_user")
					msgType := firstMapString(cfgMap, "WECHAT_MSG_TYPE", "msg_type")
					if corpID == "" || appSecret == "" {
						continue
					}
					chName := name
					if chName == "" {
						chName = "wechat"
					}
					regs = append(regs, notify.ChannelRegistration{
						Driver: notify.NewWeComClient(notify.WeComConfig{
							Name:          chName,
							CorpID:        corpID,
							AppSecret:     appSecret,
							AgentID:       agentID,
							ProxyURL:      proxyURL,
							DefaultToUser: toUser,
							MsgType:       msgType,
						}),
						Type:     "wechat",
						Switches: switches,
					})

				case "apppush", "webhook", "bark", "gotify", "pushplus":
					provider := strings.ToLower(strings.TrimSpace(firstMapString(cfgMap, "provider")))
					if provider == "" {
						if tp == "apppush" {
							switch {
							case firstMapString(cfgMap, "WEBHOOK_URL", "webhook_url") != "":
								provider = notify.AppPushProviderWebhook
							case firstMapString(cfgMap, "BARK_SERVER", "BARK_KEY", "bark_key") != "":
								provider = notify.AppPushProviderBark
							case firstMapString(cfgMap, "GOTIFY_URL", "GOTIFY_TOKEN") != "":
								provider = notify.AppPushProviderGotify
							case firstMapString(cfgMap, "PUSHPLUS_TOKEN") != "":
								provider = notify.AppPushProviderPushPlus
							default:
								provider = notify.AppPushProviderWebhook
							}
						} else {
							provider = tp
						}
					}
					serverURL := firstMapString(cfgMap, "server_url", "url", "WEBHOOK_URL", "webhook_url", "BARK_SERVER", "GOTIFY_URL", "PUSHPLUS_URL")
					tok := firstMapString(cfgMap, "token", "key", "api_key", "PUSH_RELAY_KEY", "BARK_KEY", "bark_key", "GOTIFY_TOKEN", "PUSHPLUS_TOKEN", "bearer_token")
					if serverURL == "" && tok == "" {
						continue
					}
					allowPrivate := false
					if av, exists := cfgMap["allow_private_network"]; exists {
						if b, ok := parseFlexBool(av); ok {
							allowPrivate = b
						}
					} else if av, exists := cfgMap["allow_private"]; exists {
						if b, ok := parseFlexBool(av); ok {
							allowPrivate = b
						}
					}
					chName := name
					if chName == "" {
						chName = tp
					}
					regs = append(regs, notify.ChannelRegistration{
						Driver: notify.NewAppPushClient(notify.AppPushConfig{
							Name:                chName,
							Provider:            provider,
							ServerURL:           serverURL,
							TokenOrKey:          tok,
							Group:               firstMapString(cfgMap, "group"),
							Template:            firstMapString(cfgMap, "template"),
							Priority:            parseFlexInt(cfgMap["priority"]),
							AllowPrivateNetwork: allowPrivate,
						}),
						Type:     tp,
						Switches: switches,
					})
				default:
					if tp != "" && sysLog != nil {
						sysLog.WarnContext(ctx, "忽略暂不支持的通知渠道类型", "name", name, "type", tp)
					}
				}
			}
		}
	}
	dispatcher.ReplaceAllWithMeta(regs, loadGlobalDisabledSwitches(ctx, database))
	return firstTG
}

func loadTemplateForEvent(ctx context.Context, database *db.DB, templateType string) any {
	if database != nil {
		if raw, ok, err := database.GetConfig(ctx, "NotificationTemplates"); err == nil && ok && raw != nil {
			if m, isMap := raw.(map[string]any); isMap {
				repaired, _ := notify.RepairLegacyNotificationTemplates(m)
				if val, exists := repaired[templateType]; exists && val != nil {
					if s, isStr := val.(string); !isStr || strings.TrimSpace(s) != "" {
						return val
					}
				}
			}
		}
	}
	return notify.DefaultNotificationTemplate(templateType)
}

func applyRenderedTemplateToMsg(ctx context.Context, database *db.DB, templateType string, tplVars map[string]any, msg *domain.NotificationMessage) {
	if msg == nil {
		return
	}
	rawTpl := loadTemplateForEvent(ctx, database, templateType)
	if rawTpl == nil {
		return
	}
	rendered, err := notify.RenderNotificationTemplate(rawTpl, tplVars)
	if err != nil || rendered == nil {
		return
	}
	if rendered.Title != "" {
		msg.Title = rendered.Title
	}
	if rendered.Text != "" {
		msg.Text = rendered.Text
	}
	if rendered.RichHTML != "" {
		msg.RichHTML = rendered.RichHTML
	}
	if rendered.RichMarkdown != "" {
		msg.RichMarkdown = rendered.RichMarkdown
	}
	if rendered.ParseMode != "" {
		msg.ParseMode = rendered.ParseMode
	}
	if rendered.Image != "" {
		msg.Image = rendered.Image
	}
	if rendered.Link != "" {
		msg.Link = rendered.Link
	}
}

func formatCompactSeasonEpisode(season int, episodes []int) string {
	var sb strings.Builder
	if season > 0 {
		sb.WriteString(fmt.Sprintf("S%02d", season))
	}
	if epRange := chain.FormatEpisodesRange(episodes); epRange != "" {
		sb.WriteString(epRange)
	}
	return sb.String()
}

// bindNotificationEvents 订阅核心业务事件，读取 NotificationTemplates 渲染普通模板与 telegram_rich_html 并异步投递（绝不泄漏凭据）。
// 对整理入库事件启用「活跃上传/批量循环感知 + 滑动防抖」聚合器，根治整季/批量入库刷屏。
func bindNotificationEvents(bus *eventbus.Bus, database *db.DB, notifier *notify.Dispatcher, catMatcher *metainfo.CategoryMatcher, transferChain *chain.TransferChain) func() {
	if bus == nil || notifier == nil {
		return func() {}
	}
	enqueue := func(msg domain.NotificationMessage) {
		if len(notifier.Channels()) == 0 {
			return
		}
		_ = notifier.Enqueue(msg)
	}

	var pendingChecker func(tmdbID int, title string, season int, downloadHash string) bool
	if transferChain != nil {
		pendingChecker = transferChain.HasPendingTransferForGroup
	}
	transferFailAgg := newTransferFailNotifyAggregator(
		defaultTransferFailNotifyDebounce,
		defaultTransferFailNotifyMaxWait,
		func(_ context.Context, batch *aggregatedTransferFailBatch) {
			if batch == nil {
				return
			}
			msg := buildTransferFailedNotification(batch, time.Now())
			if strings.TrimSpace(msg.Title) == "" {
				return
			}
			enqueue(msg)
		},
	)

	transferAgg := newTransferNotifyAggregator(
		defaultTransferNotifyDebounce,
		defaultTransferNotifyRecheck,
		defaultTransferNotifyMaxWait,
		pendingChecker,
		func(ctx context.Context, batch *aggregatedTransferBatch) {
			if batch == nil {
				return
			}
			name := strings.TrimSpace(batch.Title)
			if name == "" {
				name = batch.FirstRelPath.Base()
			}
			year := strings.TrimSpace(batch.Year)
			titleYear := name
			if year != "" && !strings.Contains(name, "("+year+")") {
				titleYear = fmt.Sprintf("%s (%s)", name, year)
			}
			category := strings.TrimSpace(batch.Category)
			if category == "" && catMatcher != nil {
				category = strings.TrimSpace(catMatcher.MatchMediaInfo(&domain.MediaInfo{
					Title:  name,
					Year:   year,
					Type:   batch.MediaType,
					TMDBID: batch.TMDBID,
				}))
			}
			eps := batch.sortedEpisodes()
			resTerm := strings.TrimSpace(batch.ResourceTerm)
			totalSizeText := formatHumanBytes(batch.TotalSize)
			seCompact := formatCompactSeasonEpisode(batch.Season, eps)
			fallbackTitle := fmt.Sprintf("🎬 入库完成：%s", titleYear)
			var lines []string
			if se := formatSeasonEpisodesText(batch.Season, eps); se != "" {
				lines = append(lines, "季集："+se)
			}
			if category != "" {
				lines = append(lines, "分类："+category)
			}
			if resTerm != "" {
				lines = append(lines, "规格："+resTerm)
			}
			if totalSizeText != "-" {
				lines = append(lines, "大小："+totalSizeText)
			}
			switch {
			case batch.HasCloud && batch.HasLocal:
				lines = append(lines, "目标存储：本地媒体库 + 115 云端")
			case batch.HasCloud:
				lines = append(lines, "目标存储：115 云端 + STRM")
			default:
				lines = append(lines, "目标存储：本地媒体库")
			}
			fileCount := batch.FileCount
			if fileCount <= 0 {
				fileCount = len(eps)
				if fileCount <= 0 {
					fileCount = 1
				}
			}
			if fileCount > 1 {
				lines = append(lines, fmt.Sprintf("入库数量：共 %d 个文件", fileCount))
			} else if batch.FirstRelPath != "" {
				lines = append(lines, "入库路径："+batch.FirstRelPath.String())
			}
			img := strings.TrimSpace(batch.Image)
			msg := domain.NotificationMessage{
				MType: "整理入库",
				Title: fallbackTitle,
				Text:  strings.Join(lines, "\n"),
				Image: img,
			}
			var voteArg any = ""
			if batch.VoteAverage > 0 {
				voteArg = batch.VoteAverage
			}
			tplVars := map[string]any{
				"title":          name,
				"year":           year,
				"title_year":     titleYear,
				"season":         batch.Season,
				"season_episode": seCompact,
				"type":           string(batch.MediaType),
				"category":       category,
				"vote_average":   voteArg,
				"resource_term":  resTerm,
				"file_count":     fileCount,
				"total_size":     totalSizeText,
				"poster":         img,
				"backdrop":       img,
				"image":          img,
				"err_msg":        "",
				"current_time":   time.Now().Format("2006-01-02 15:04:05"),
			}
			applyRenderedTemplateToMsg(ctx, database, notify.TemplateTypeOrganizeSuccess, tplVars, &msg)
			enqueue(msg)
		},
	)

	unsubs := []func(){
		bus.Subscribe(domain.EventSubscribeAdded, func(ctx context.Context, ev domain.Event) {
			sub := extractSubscribePayload(ev.Payload)
			if sub == nil {
				return
			}
			titleYear := formatSubTitle(sub)
			seasonFmt := ""
			if sub.Type == domain.MediaTypeTV && sub.Season > 0 {
				seasonFmt = fmt.Sprintf("S%02d", sub.Season)
			}
			category := strings.TrimSpace(sub.MediaCategory)
			if category == "" && catMatcher != nil {
				category = strings.TrimSpace(catMatcher.MatchMediaInfo(&domain.MediaInfo{
					Title:  sub.Name,
					Year:   sub.Year,
					Type:   sub.Type,
					TMDBID: sub.TMDBID,
				}))
			}
			fallbackTitle := fmt.Sprintf("📌 新增订阅：%s", titleYear)
			var lines []string
			lines = append(lines, fmt.Sprintf("类型：%s", sub.Type))
			if category != "" {
				lines = append(lines, fmt.Sprintf("分类：%s", category))
			}
			if seasonFmt != "" {
				lines = append(lines, fmt.Sprintf("季号：%s", seasonFmt))
			}
			if sub.TotalEpisode > 0 {
				lines = append(lines, fmt.Sprintf("总集数：%d 集（待播/缺集：%d）", sub.TotalEpisode, sub.LackEpisode))
			}
			if sub.BestVersion {
				lines = append(lines, "洗版模式：已开启")
			}
			img := strings.TrimSpace(sub.Backdrop)
			if img == "" {
				img = strings.TrimSpace(sub.Poster)
			}
			msg := domain.NotificationMessage{
				MType:    "订阅",
				Title:    fallbackTitle,
				Text:     strings.Join(lines, "\n"),
				Image:    img,
				Username: sub.Username,
			}
			tplVars := map[string]any{
				"title":        sub.Name,
				"year":         sub.Year,
				"title_year":   titleYear,
				"season":       sub.Season,
				"season_fmt":   seasonFmt,
				"type":         string(sub.Type),
				"category":     category,
				"vote_average": sub.Vote,
				"username":     sub.Username,
				"overview":     sub.Description,
				"poster":       sub.Poster,
				"backdrop":     sub.Backdrop,
				"current_time": time.Now().Format("2006-01-02 15:04:05"),
			}
			applyRenderedTemplateToMsg(ctx, database, notify.TemplateTypeSubscribeAdded, tplVars, &msg)
			enqueue(msg)
		}),
		bus.Subscribe(domain.EventSubscribeComplete, func(ctx context.Context, ev domain.Event) {
			sub := extractSubscribePayload(ev.Payload)
			if sub == nil {
				return
			}
			titleYear := formatSubTitle(sub)
			seasonFmt := ""
			if sub.Type == domain.MediaTypeTV && sub.Season > 0 {
				seasonFmt = fmt.Sprintf("S%02d", sub.Season)
			}
			fallbackTitle := fmt.Sprintf("✅ 订阅完成：%s", titleYear)
			var lines []string
			lines = append(lines, fmt.Sprintf("类型：%s", sub.Type))
			if seasonFmt != "" {
				lines = append(lines, fmt.Sprintf("季号：%s", seasonFmt))
			}
			if len(sub.CompletedEpisodes) > 0 {
				lines = append(lines, fmt.Sprintf("已集齐：%d 集，已自动归档完成", len(sub.CompletedEpisodes)))
			} else {
				lines = append(lines, "状态：已入库并归档完成")
			}
			img := strings.TrimSpace(sub.Backdrop)
			if img == "" {
				img = strings.TrimSpace(sub.Poster)
			}
			msg := domain.NotificationMessage{
				MType:    "订阅",
				Title:    fallbackTitle,
				Text:     strings.Join(lines, "\n"),
				Image:    img,
				Username: sub.Username,
			}
			tplVars := map[string]any{
				"title":        sub.Name,
				"year":         sub.Year,
				"title_year":   titleYear,
				"season":       sub.Season,
				"season_fmt":   seasonFmt,
				"type":         string(sub.Type),
				"category":     sub.MediaCategory,
				"vote_average": sub.Vote,
				"username":     sub.Username,
				"overview":     sub.Description,
				"msgstr":       "订阅",
				"poster":       sub.Poster,
				"backdrop":     sub.Backdrop,
				"current_time": time.Now().Format("2006-01-02 15:04:05"),
			}
			applyRenderedTemplateToMsg(ctx, database, notify.TemplateTypeSubscribeComplete, tplVars, &msg)
			enqueue(msg)
		}),
		bus.Subscribe(domain.EventTransferComplete, func(_ context.Context, ev domain.Event) {
			p, ok := extractTransferCompletePayload(ev.Payload)
			if !ok || p.Skipped {
				return
			}
			transferAgg.Add(p)
		}),
		bus.Subscribe(domain.EventDownloadAdded, func(ctx context.Context, ev domain.Event) {
			m, ok := ev.Payload.(map[string]any)
			if !ok || m == nil {
				return
			}
			titleYear := firstMapString(m, "title_year", "title", "torrent_title")
			if titleYear == "" {
				titleYear = "新下载任务"
			}
			msg := domain.NotificationMessage{
				MType:    "资源下载",
				Title:    titleYear + " 开始下载",
				Text:     firstMapString(m, "description", "torrent_title"),
				Image:    firstMapString(m, "image", "backdrop", "poster"),
				Link:     firstMapString(m, "page_url", "link"),
				Username: firstMapString(m, "username"),
			}
			tplVars := make(map[string]any, len(m)+2)
			for k, v := range m {
				tplVars[k] = v
			}
			if _, has := tplVars["title_year"]; !has {
				tplVars["title_year"] = titleYear
			}
			if _, has := tplVars["current_time"]; !has {
				tplVars["current_time"] = time.Now().Format("2006-01-02 15:04:05")
			}
			applyRenderedTemplateToMsg(ctx, database, notify.TemplateTypeDownloadAdded, tplVars, &msg)
			enqueue(msg)
		}),
		bus.Subscribe(domain.EventTransferFailed, func(_ context.Context, ev domain.Event) {
			p, ok := extractTransferFailedPayload(ev.Payload)
			if !ok {
				return
			}
			transferFailAgg.Add(p)
		}),
		bus.Subscribe(domain.EventWebhookReceived, func(_ context.Context, ev domain.Event) {
			wh, ok := extractWebhookEventPayload(ev.Payload)
			if !ok {
				return
			}
			// 删片事件由同步删除专用通知发出，此处避免重复推送
			evLower := strings.ToLower(strings.TrimSpace(wh.Event))
			if strings.Contains(evLower, "delete") || strings.Contains(evLower, "remove") {
				return
			}
			var (
				mtype       string
				titlePrefix string
			)
			switch {
			case evLower == "playback.start" || evLower == "playbackstart" || evLower == "media.play":
				mtype = "媒体播放"
				titlePrefix = "▶️ 开始播放"
			case evLower == "playback.stop" || evLower == "playbackstop" || evLower == "media.stop":
				mtype = "媒体播放"
				titlePrefix = "⏹️ 停止播放"
			case evLower == "library.new" || evLower == "itemadded" || evLower == "media.added":
				mtype = "媒体入库"
				titlePrefix = "🎬 新媒体入库"
			default:
				return
			}
			itemName := strings.TrimSpace(wh.ItemName)
			if itemName == "" {
				return
			}
			title := fmt.Sprintf("%s：%s", titlePrefix, itemName)
			var lines []string
			if srv := strings.TrimSpace(wh.ServerName); srv != "" {
				lines = append(lines, "服务器："+srv)
			} else if ch := strings.TrimSpace(wh.Channel); ch != "" {
				lines = append(lines, "来源："+ch)
			}
			if u := strings.TrimSpace(wh.UserName); u != "" {
				lines = append(lines, "用户："+u)
			}
			if dev := strings.TrimSpace(wh.DeviceName); dev != "" {
				lines = append(lines, "设备："+dev)
			} else if cli := strings.TrimSpace(wh.Client); cli != "" {
				lines = append(lines, "客户端："+cli)
			}
			if sn, err1 := strconv.Atoi(strings.TrimSpace(wh.SeasonID)); err1 == nil && sn > 0 {
				if ep, err2 := strconv.Atoi(strings.TrimSpace(wh.EpisodeID)); err2 == nil && ep > 0 {
					lines = append(lines, fmt.Sprintf("季集：S%02dE%02d", sn, ep))
				} else {
					lines = append(lines, fmt.Sprintf("季号：S%02d", sn))
				}
			}
			enqueue(domain.NotificationMessage{
				MType:    mtype,
				Title:    title,
				Text:     strings.Join(lines, "\n"),
				Username: wh.UserName,
			})
		}),
	}

	return func() {
		for _, fn := range unsubs {
			if fn != nil {
				fn()
			}
		}
		transferAgg.CloseAndFlush()
		transferFailAgg.CloseAndFlush()
	}
}

// bindConfigHotReload 监听 EventConfigUpdated 事件，对核心运行期管理器实现零重启热重载。
func bindConfigHotReload(
	bus *eventbus.Bus,
	database *db.DB,
	cfgMgr *config.Manager,
	dlMgr *downloader.MultiManager,
	msMgr *mediaserver.Manager,
	notifier *notify.Dispatcher,
	filterEngine *filter.Engine,
	lexEngine *metainfo.Engine,
	tmdbCli *metadata.TMDBClient,
	tvdbCli *metadata.TVDBClient,
	transferChain *chain.TransferChain,
	strmWriter *strm.Writer,
	strmAuditor *strm.Auditor,
	treeSync *cloud115.TreeSynchronizer,
	webhookProc *mediaserver.WebhookProcessor,
	apiServer *api.Server,
	defaultMediaRoot, defaultStrmRoot, defaultRedirectBaseURL string,
	sysLog interface {
		InfoContext(context.Context, string, ...any)
		WarnContext(context.Context, string, ...any)
	},
	reloadNotifiersFn func(context.Context) *notify.TelegramClient,
	reloadMetadataFn func(context.Context),
) func() {
	if bus == nil {
		return func() {}
	}
	return bus.Subscribe(domain.EventConfigUpdated, func(ctx context.Context, ev domain.Event) {
		keys := extractUpdatedConfigKeys(ev.Payload)
		if len(keys) == 0 {
			return
		}
		reloadLex := false
		reloadNotifiers := false
		reloadMetadata := false
		for _, key := range keys {
			switch key {
			case "Downloaders":
				loadDownloadersFromDB(ctx, database, dlMgr, sysLog)
				loadDownloaderTagPoliciesFromDB(ctx, database, cfgMgr, dlMgr, sysLog)
			case "TORRENT_TAG", "Env:TORRENT_TAG", "TransferExcludeTags", "TRANSFER_EXCLUDE_TAGS", "Env:TRANSFER_EXCLUDE_TAGS":
				loadDownloaderTagPoliciesFromDB(ctx, database, cfgMgr, dlMgr, sysLog)
			case "MediaServers":
				loadMediaServersFromDB(ctx, database, msMgr, sysLog)
			case "Notifications", "NotificationSwitchs":
				reloadNotifiers = true
			case "PROXY_HOST", "Env:PROXY_HOST":
				reloadNotifiers = true
				reloadMetadata = true
			case "StructuredFilterProfiles":
				if filterEngine != nil && database != nil {
					filterEngine.SetProfiles(api.LoadStructuredFilterProfiles(ctx, database))
				}
			case "SearchFilterRuleGroups", "SubscribeFilterRuleGroups", "BestVersionFilterRuleGroups":
				if filterEngine != nil && database != nil {
					api.SyncAllSceneFilterRuleGroups(ctx, database, filterEngine)
				}
			case "CustomIdentifiers", "CustomReleaseGroups", "ContentVariantRules", "EpisodeFormatRules", "WordsSyncSources", "Customization", "CustomizationMarkers":
				reloadLex = true
			case "TMDB_API_KEY", "Env:TMDB_API_KEY", "TMDB_API_DOMAIN", "Env:TMDB_API_DOMAIN", "TMDB_IMAGE_DOMAIN", "Env:TMDB_IMAGE_DOMAIN", "TVDB_V4_API_KEY", "Env:TVDB_V4_API_KEY":
				reloadMetadata = true
			case "Directories", "U115StrmConfig", "MP_PUBLIC_URL", "Env:MP_PUBLIC_URL", "PUBLIC_URL", "Env:PUBLIC_URL":
				if database != nil {
					localRoot := resolveLocalLibraryRoot(ctx, database, defaultMediaRoot)
					applyStrmRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL, localRoot, strmWriter, strmAuditor, treeSync, transferChain)
					if webhookProc != nil {
						webhookProc.SetSyncDeletePolicy(api.LoadSyncDeleteRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL).ToPolicy())
					}
				}
			case api.SyncDeleteConfigKey, "EmbyDeleteConfirmEnabled":
				if database != nil && webhookProc != nil {
					webhookProc.SetSyncDeletePolicy(api.LoadSyncDeleteRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL).ToPolicy())
				}
			}
		}
		if reloadNotifiers {
			var tgCli *notify.TelegramClient
			if reloadNotifiersFn != nil {
				tgCli = reloadNotifiersFn(ctx)
			} else {
				tgCli = loadNotifiersFromDB(ctx, database, notifier, sysLog, nil)
			}
			if apiServer != nil {
				apiServer.SetTelegramClient(tgCli)
			}
		}
		if reloadMetadata && reloadMetadataFn != nil {
			reloadMetadataFn(ctx)
		}
		if reloadLex && lexEngine != nil && database != nil {
			lexEngine.UpdateOptions(api.LoadNeoLexOptions(ctx, database))
		}
	})
}

func extractUpdatedConfigKeys(payload any) []string {
	m, ok := payload.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(k string) {
		k = strings.TrimSpace(k)
		if k == "" {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	if s, ok := m["key"].(string); ok {
		add(s)
	}
	switch ks := m["keys"].(type) {
	case []string:
		for _, k := range ks {
			add(k)
		}
	case []any:
		for _, item := range ks {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	case map[string]string:
		for k := range ks {
			add(k)
		}
	case map[string]any:
		for k := range ks {
			add(k)
		}
	}
	return out
}

func extractSubscribePayload(payload any) *chain.SubscribeRecord {
	switch p := payload.(type) {
	case *chain.SubscribeRecord:
		return p
	case chain.SubscribeRecord:
		cp := p
		return &cp
	default:
		return nil
	}
}

func extractTransferCompletePayload(payload any) (chain.TransferCompleteEventPayload, bool) {
	switch p := payload.(type) {
	case chain.TransferCompleteEventPayload:
		return p, true
	case *chain.TransferCompleteEventPayload:
		if p != nil {
			return *p, true
		}
	}
	return chain.TransferCompleteEventPayload{}, false
}

func extractTransferFailedPayload(payload any) (chain.TransferFailedEventPayload, bool) {
	switch p := payload.(type) {
	case chain.TransferFailedEventPayload:
		return p, true
	case *chain.TransferFailedEventPayload:
		if p != nil {
			return *p, true
		}
	}
	return chain.TransferFailedEventPayload{}, false
}

func formatSubTitle(sub *chain.SubscribeRecord) string {
	if sub == nil {
		return ""
	}
	if strings.TrimSpace(sub.Year) != "" {
		return fmt.Sprintf("%s (%s)", sub.Name, strings.TrimSpace(sub.Year))
	}
	return sub.Name
}

func formatSeasonEpisodesText(season int, episodes []int) string {
	var parts []string
	if season > 0 {
		parts = append(parts, fmt.Sprintf("S%02d", season))
	}
	var epStrs []string
	for _, ep := range episodes {
		if ep > 0 {
			epStrs = append(epStrs, fmt.Sprintf("E%02d", ep))
		}
	}
	if len(epStrs) > 0 {
		parts = append(parts, strings.Join(epStrs, ","))
	}
	return strings.Join(parts, " ")
}

var reNotifySecretKV = regexp.MustCompile(`(?i)\b(token|api_?key|passkey|cookie|password|secret|authorization)\s*([=:])\s*([^\s&;,]+)`)

func sanitizeNotificationReason(reason string) string {
	s := strings.TrimSpace(reason)
	s = reNotifySecretKV.ReplaceAllString(s, "$1$2******")
	if len(s) > 240 {
		s = s[:240] + "..."
	}
	return s
}

func parseFlexBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case float64:
		return x != 0, true
	case int:
		return x != 0, true
	case int64:
		return x != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off", "":
			return false, true
		}
	}
	return false, false
}

func parseFlexInt(vals ...any) int {
	for _, v := range vals {
		switch x := v.(type) {
		case int:
			if x != 0 {
				return x
			}
		case int64:
			if x != 0 {
				return int(x)
			}
		case float64:
			if x != 0 {
				return int(x)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil && n != 0 {
				return n
			}
		}
	}
	return 0
}

func parseDownloaderPathMappings(raw any) []downloader.PathMapping {
	if raw == nil {
		return nil
	}
	var out []downloader.PathMapping
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			switch it := item.(type) {
			case []any:
				if len(it) >= 2 {
					r, _ := it[0].(string)
					l, _ := it[1].(string)
					if strings.TrimSpace(r) != "" && strings.TrimSpace(l) != "" {
						out = append(out, downloader.PathMapping{RemotePrefix: strings.TrimSpace(r), LocalPrefix: strings.TrimSpace(l)})
					}
				}
			case map[string]any:
				r := firstMapString(it, "remote_prefix", "remote", "from", "download_path")
				l := firstMapString(it, "local_prefix", "local", "to", "local_path")
				if r != "" && l != "" {
					out = append(out, downloader.PathMapping{RemotePrefix: r, LocalPrefix: l})
				}
			case string:
				if idx := strings.IndexByte(it, ':'); idx > 0 {
					r := strings.TrimSpace(it[:idx])
					l := strings.TrimSpace(it[idx+1:])
					if r != "" && l != "" {
						out = append(out, downloader.PathMapping{RemotePrefix: r, LocalPrefix: l})
					}
				}
			}
		}
	case string:
		for _, line := range strings.Split(v, "\n") {
			line = strings.TrimSpace(line)
			if idx := strings.IndexByte(line, ':'); idx > 0 {
				r := strings.TrimSpace(line[:idx])
				l := strings.TrimSpace(line[idx+1:])
				if r != "" && l != "" {
					out = append(out, downloader.PathMapping{RemotePrefix: r, LocalPrefix: l})
				}
			}
		}
	}
	return out
}

func parseStringListAny(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		var out []string
		for _, part := range strings.Split(v, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func autoStartNeoWarpIfConfigured(ctx context.Context, database *db.DB, ctrl *neoWarpController, sysLog interface{ WarnContext(context.Context, string, ...any) }) {
	cfg := api.DefaultMediaProxyConfig()
	if raw, ok, _ := database.GetConfig(ctx, "NeoWarpConfig"); ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			_ = json.Unmarshal(b, &cfg)
		}
	}
	if envListen := strings.TrimSpace(os.Getenv("NEO_WARP_LISTEN")); envListen != "" {
		cfg.ListenAddr = envListen
	}
	if !cfg.Enabled || strings.TrimSpace(cfg.ListenAddr) == "" || strings.TrimSpace(cfg.UpstreamURL) == "" {
		return
	}
	if err := ctrl.Start(ctx, cfg); err != nil && sysLog != nil {
		sysLog.WarnContext(ctx, "自动启动 Neo-Warp 302 反代失败", "error", err.Error())
	}
}

// syncRemoteWordsSources 从 WordsSyncSources 中启用的远程 HTTP 词表拉取词条并持久化回 systemconfig，返回更新源数与词条总数。
func syncRemoteWordsSources(ctx context.Context, database *db.DB, report scheduler.ProgressReporter) (int, int) {
	if database == nil {
		return 0, 0
	}
	raw, ok, err := database.GetConfig(ctx, "WordsSyncSources")
	if err != nil || !ok || raw == nil {
		return 0, 0
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return 0, 0
	}
	var sources []metainfo.WordsSyncSource
	if err := json.Unmarshal(b, &sources); err != nil || len(sources) == 0 {
		return 0, 0
	}
	cli := &http.Client{Timeout: 15 * time.Second}
	updatedSources := 0
	totalWords := 0
	for i := range sources {
		src := &sources[i]
		u := strings.TrimSpace(src.URL)
		if !src.Enabled || u == "" {
			continue
		}
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if rerr != nil {
			continue
		}
		resp, derr := cli.Do(req)
		if derr != nil {
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if rerr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
			continue
		}
		var words []string
		for _, line := range strings.Split(string(body), "\n") {
			ln := strings.TrimSpace(line)
			if ln == "" || strings.HasPrefix(ln, "#") {
				continue
			}
			words = append(words, ln)
		}
		src.Words = words
		updatedSources++
		totalWords += len(words)
		if report != nil {
			report(float64(i+1)*100/float64(len(sources)), "同步远程词表: "+src.Name, nil)
		}
	}
	if updatedSources > 0 {
		_ = database.SetConfig(ctx, "WordsSyncSources", sources)
	}
	return updatedSources, totalWords
}

func formatHumanBytes(b int64) string {
	if b <= 0 {
		return "-"
	}
	const gb = 1024.0 * 1024.0 * 1024.0
	const mb = 1024.0 * 1024.0
	const kb = 1024.0
	f := float64(b)
	switch {
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	default:
		return fmt.Sprintf("%.0f KB", f/kb)
	}
}

func parseFlexScheduleIntervalVal(raw any) (configured bool, disabled bool, minutes int) {
	if raw == nil {
		return false, false, 0
	}
	switch v := raw.(type) {
	case int:
		if v <= 0 {
			return true, true, 0
		}
		return true, false, v
	case int64:
		if v <= 0 {
			return true, true, 0
		}
		return true, false, int(v)
	case float64:
		if v <= 0 {
			return true, true, 0
		}
		return true, false, int(v)
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "" {
			return false, false, 0
		}
		if s == "0" || s == "off" || s == "false" || s == "disabled" {
			return true, true, 0
		}
		if n, err := strconv.Atoi(s); err == nil {
			if n <= 0 {
				return true, true, 0
			}
			return true, false, n
		}
	}
	return false, false, 0
}

func resolveBuiltinIntervalSetting(
	ctx context.Context,
	cfgMgr *config.Manager,
	database *db.DB,
	envKey, strategyScheduleKey, strategyIntervalKey string,
) (configured bool, disabled bool, minutes int) {
	if cfgMgr != nil && envKey != "" {
		if raw, ok := cfgMgr.GetRuntimeEnv(ctx, envKey); ok && raw != nil {
			if cfg, dis, mins := parseFlexScheduleIntervalVal(raw); cfg {
				configured = true
				if dis {
					return true, true, 0
				}
				minutes = mins
			}
		}
	}
	if !configured && database != nil && envKey != "" {
		if raw, ok, err := database.GetConfig(ctx, "Env:"+envKey); err == nil && ok && raw != nil {
			if cfg, dis, mins := parseFlexScheduleIntervalVal(raw); cfg {
				configured = true
				if dis {
					return true, true, 0
				}
				minutes = mins
			}
		}
	}
	if database != nil {
		if raw, ok, err := database.GetConfig(ctx, "FilterSubscribeStrategy"); err == nil && ok {
			if m, isMap := raw.(map[string]any); isMap {
				if strategyScheduleKey != "" {
					if enabled, has := m[strategyScheduleKey]; has {
						if b, isBool := enabled.(bool); isBool && !b {
							return true, true, 0
						}
					}
				}
				if strategyIntervalKey != "" {
					if iv, has := m[strategyIntervalKey]; has && iv != nil {
						if cfg, dis, mins := parseFlexScheduleIntervalVal(iv); cfg {
							if dis {
								return true, true, 0
							}
							if !configured {
								configured = true
								minutes = mins
							}
						}
					}
				}
			}
		}
	}
	return configured, false, minutes
}

// isSubscribeRSSDisabled 判断定时 RSS 巡检是否已被用户显式关闭。
func isSubscribeRSSDisabled(ctx context.Context, cfgMgr *config.Manager, database *db.DB) bool {
	_, disabled, _ := resolveBuiltinIntervalSetting(ctx, cfgMgr, database, "SUBSCRIBE_RSS_INTERVAL", "subscribe_rss_schedule", "subscribe_rss_interval")
	return disabled
}

// isSubscribeSearchDisabled 判断定时补搜是否已被用户显式关闭（间隔为 0 / off 或开关置 false）。
func isSubscribeSearchDisabled(ctx context.Context, cfgMgr *config.Manager, database *db.DB) bool {
	_, disabled, _ := resolveBuiltinIntervalSetting(ctx, cfgMgr, database, "SUBSCRIBE_SEARCH_INTERVAL", "subscribe_search_schedule", "subscribe_search_interval")
	return disabled
}

// ==================== 工作流 L4 Gateway 业务适配器 ====================

type workflowSearchGateway struct {
	searchChain *chain.SearchChain
	database    *db.DB
	siteChain   *chain.SiteChain
}

var _ workflow.SearchGateway = (*workflowSearchGateway)(nil)

func (g *workflowSearchGateway) resolveSites(ctx context.Context, sites []int64) []int64 {
	if len(sites) > 0 {
		return sites
	}
	return loadIndexerSiteIDsFromDB(ctx, g.database, g.siteChain)
}

func convertSearchItemsToWorkflowTorrents(items []indexer.SearchResultItem) []workflow.TorrentContext {
	out := make([]workflow.TorrentContext, 0, len(items))
	for _, it := range items {
		tor := it.Torrent
		out = append(out, workflow.TorrentContext{
			MetaInfo:       it.Parsed,
			MediaInfo:      it.Media,
			TorrentInfo:    &tor,
			FilterDecision: it.Decision,
		})
	}
	return out
}

func (g *workflowSearchGateway) SearchByTitle(ctx context.Context, title string, sites []int64) ([]workflow.TorrentContext, error) {
	if g.searchChain == nil {
		return nil, errors.New("站源搜索链未初始化")
	}
	targetSites := g.resolveSites(ctx, sites)
	items, err := g.searchChain.SearchStream(ctx, chain.SearchChainParams{
		Keywords:      []string{strings.TrimSpace(title)},
		SiteIDs:       targetSites,
		DisableFilter: true,
	}, nil)
	if err != nil {
		return nil, err
	}
	return convertSearchItemsToWorkflowTorrents(items), nil
}

func (g *workflowSearchGateway) SearchByMedia(ctx context.Context, media domain.MediaInfo, sites []int64) ([]workflow.TorrentContext, error) {
	if g.searchChain == nil {
		return nil, errors.New("站源搜索链未初始化")
	}
	targetSites := g.resolveSites(ctx, sites)
	m := media
	items, err := g.searchChain.SearchStream(ctx, chain.SearchChainParams{
		Media:         &m,
		MediaType:     m.Type,
		Season:        m.Season,
		SiteIDs:       targetSites,
		DisableFilter: true,
	}, nil)
	if err != nil {
		return nil, err
	}
	return convertSearchItemsToWorkflowTorrents(items), nil
}

type workflowRSSGateway struct {
	database *db.DB
}

var _ workflow.RSSGateway = (*workflowRSSGateway)(nil)

func (g *workflowRSSGateway) FetchRSS(ctx context.Context, req workflow.RSSRequest) ([]workflow.RSSItem, error) {
	rssURL := strings.TrimSpace(req.URL)
	if rssURL == "" {
		return nil, errors.New("RSS 地址为空")
	}
	timeout := time.Duration(req.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if req.Proxy {
		proxyStr := resolveProxyHostFromDB(ctx, g.database)
		if proxyStr != "" {
			cand := proxyStr
			if !strings.Contains(cand, "://") {
				cand = "http://" + cand
			}
			if pu, err := url.Parse(cand); err == nil && pu.Host != "" {
				tr.Proxy = http.ProxyURL(pu)
			}
		} else {
			tr.Proxy = http.ProxyFromEnvironment
		}
	} else {
		tr.Proxy = nil
	}
	cli := &http.Client{Timeout: timeout, Transport: tr}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, rssURL, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	for k, v := range req.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			httpReq.Header.Set(k, v)
		}
	}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	torrents, err := indexer.ParseRSSStreamWithURL(io.LimitReader(resp.Body, 8<<20), nil, rssURL)
	if err != nil {
		return nil, err
	}
	out := make([]workflow.RSSItem, 0, len(torrents))
	for _, t := range torrents {
		var pubPtr *time.Time
		if dt, ok := workflow.ParseTorrentPubDate(t.PubDate); ok {
			dtCopy := dt
			pubPtr = &dtCopy
		}
		out = append(out, workflow.RSSItem{
			Title:       t.Title,
			Description: t.Description,
			Enclosure:   t.Enclosure,
			Link:        t.PageURL,
			Size:        t.Size,
			Labels:      append([]string(nil), t.Labels...),
			PubDate:     pubPtr,
		})
	}
	return out, nil
}

type workflowDownloadGateway struct {
	dlMgr      *downloader.MultiManager
	dlAdapter  *chain.DownloaderDispatcherAdapter
	bus        domain.EventPublisher
	recognizer domain.MediaRecognizer
}

var _ workflow.DownloadGateway = (*workflowDownloadGateway)(nil)

func (g *workflowDownloadGateway) DownloadSingle(ctx context.Context, req workflow.DownloadAddRequest) (string, error) {
	if g.dlAdapter == nil || req.Torrent.TorrentInfo == nil {
		return "", errors.New("下载分发服务不可用或种子为空")
	}
	sub := &chain.SubscribeRecord{
		Downloader: strings.TrimSpace(req.Downloader),
		SavePath:   strings.TrimSpace(req.SavePath),
	}
	if req.Torrent.MediaInfo != nil {
		m := req.Torrent.MediaInfo
		sub.Name = m.Title
		sub.Year = m.Year
		sub.Type = m.Type
		sub.TMDBID = m.TMDBID
		sub.Poster = m.PosterPath
		sub.Backdrop = m.BackdropPath
		if m.Season != nil && *m.Season > 0 {
			sub.Season = *m.Season
		}
	}
	if sub.Season <= 0 && req.Torrent.MetaInfo != nil && req.Torrent.MetaInfo.BeginSeason != nil && *req.Torrent.MetaInfo.BeginSeason > 0 {
		sub.Season = *req.Torrent.MetaInfo.BeginSeason
	}
	if sub.Season <= 0 && sub.Type == domain.MediaTypeTV {
		sub.Season = 1
	}
	dispatchCtx := ctx
	if req.OnlyLack && len(req.ExistingEpisodes) > 0 {
		completedSet := make(map[int]bool, len(req.ExistingEpisodes))
		for _, ep := range req.ExistingEpisodes {
			if ep > 0 {
				completedSet[ep] = true
			}
		}
		if len(completedSet) > 0 {
			dispatchCtx = chain.WithSubscribeDispatchMeta(ctx, chain.SubscribeDispatchMeta{
				CompletedSet: completedSet,
			})
		}
	}
	hash, err := g.dlAdapter.DispatchDownload(dispatchCtx, sub, *req.Torrent.TorrentInfo, "")
	if hash != "" && strings.TrimSpace(req.Labels) != "" && g.dlMgr != nil && (err == nil || errors.Is(err, chain.ErrTorrentAlreadyInDownloader)) {
		tags := downloader.NormalizeTags([]string{req.Labels})
		if len(tags) > 0 {
			dlName, _ := g.dlMgr.ResolveTarget(sub.Downloader, req.Torrent.TorrentInfo.SiteDownloader, req.Torrent.TorrentInfo.SitePublic)
			if drv, derr := g.dlMgr.Get(dlName); derr == nil && drv != nil {
				_ = drv.SetTorrentTags(ctx, []string{hash}, tags, true)
			}
		}
	}
	if err != nil {
		return "", err
	}
	// 新推送成功（非下载器已存在/拦截跳过）时广播 EventDownloadAdded，与订阅/Web 手动下载通知链路保持一致
	if hash != "" && g.bus != nil {
		g.publishWorkflowDownloadAdded(ctx, req, sub, hash)
	}
	return hash, nil
}

func (g *workflowDownloadGateway) publishWorkflowDownloadAdded(ctx context.Context, req workflow.DownloadAddRequest, sub *chain.SubscribeRecord, _ string) {
	tor := req.Torrent.TorrentInfo
	if tor == nil {
		return
	}
	media := req.Torrent.MediaInfo
	meta := req.Torrent.MetaInfo
	cleanTitle := strings.TrimSpace(tor.Title)
	mediaName := cleanTitle
	mediaYear := ""
	mediaType := ""
	categoryText := strings.TrimSpace(tor.Category)
	imgURL := ""
	tmdbID := 0
	doubanID := ""
	bangumiID := 0
	if media != nil {
		if t := strings.TrimSpace(media.Title); t != "" {
			mediaName = t
		}
		mediaYear = strings.TrimSpace(media.Year)
		mediaType = string(media.Type)
		if c := strings.TrimSpace(media.Category); c != "" {
			categoryText = c
		}
		imgURL = strings.TrimSpace(media.BackdropPath)
		if imgURL == "" {
			imgURL = strings.TrimSpace(media.PosterPath)
		}
		tmdbID = media.TMDBID
		doubanID = strings.TrimSpace(media.DoubanID)
		bangumiID = media.BangumiID
	} else if sub != nil {
		if t := strings.TrimSpace(sub.Name); t != "" {
			mediaName = t
		}
		mediaYear = strings.TrimSpace(sub.Year)
		mediaType = string(sub.Type)
		imgURL = strings.TrimSpace(sub.Backdrop)
		if imgURL == "" {
			imgURL = strings.TrimSpace(sub.Poster)
		}
		tmdbID = sub.TMDBID
	}
	titleYear := mediaName
	if mediaYear != "" && !strings.Contains(titleYear, mediaYear) {
		titleYear = fmt.Sprintf("%s (%s)", mediaName, mediaYear)
	}
	if meta == nil && g.recognizer != nil && cleanTitle != "" {
		if parsed, perr := g.recognizer.Parse(ctx, cleanTitle, tor.Description, nil, false); perr == nil {
			meta = parsed
		}
	}
	seasonFmt := ""
	if sub != nil && sub.Type == domain.MediaTypeTV && sub.Season > 0 {
		seasonFmt = fmt.Sprintf("S%02d", sub.Season)
	} else if meta != nil && meta.BeginSeason != nil && *meta.BeginSeason > 0 {
		seasonFmt = fmt.Sprintf("S%02d", *meta.BeginSeason)
	}
	dlEps := ""
	if meta != nil {
		if eps := extractEpisodesFromParsed(meta); len(eps) > 0 {
			dlEps = chain.FormatEpisodesRange(eps)
		}
	}
	seasonEp := strings.TrimSpace(seasonFmt + dlEps)
	resTerm := ""
	webSource := ""
	if meta != nil {
		var parts []string
		for _, p := range []string{meta.ResourcePix, meta.ResourceType, meta.VideoEncode, meta.AudioEncode} {
			if t := strings.TrimSpace(p); t != "" {
				parts = append(parts, t)
			}
		}
		resTerm = strings.Join(parts, " ")
		webSource = strings.TrimSpace(meta.WebSource)
	}
	hrText := ""
	if tor.HitAndRun {
		hrText = "是"
	}
	payload := map[string]any{
		"title_year":        titleYear,
		"type":              mediaType,
		"category":          categoryText,
		"season_fmt":        seasonFmt,
		"season_episode":    seasonEp,
		"download_episodes": dlEps,
		"site_name":         strings.TrimSpace(tor.SiteName),
		"webSource":         webSource,
		"resource_term":     resTerm,
		"size":              indexer.FormatTorrentSizeForDisplay(tor.Size),
		"original_name":     cleanTitle,
		"torrent_title":     cleanTitle,
		"page_url":          strings.TrimSpace(tor.PageURL),
		"description":       indexer.CleanTorrentDescriptionForDisplay(tor.Description, cleanTitle, mediaName),
		"seeders":           tor.Seeders,
		"volume_factor":     strings.TrimSpace(tor.Freeleech),
		"hit_and_run":       hrText,
		"labels":            strings.Join(tor.Labels, ", "),
		"pubdate":           indexer.NormalizeRSSPubDate(tor.PubDate),
		"freedate":          indexer.NormalizeRSSPubDate(tor.FreeDate),
		"image":             imgURL,
		"username":          "工作流",
	}
	if tmdbID > 0 {
		payload["tmdbid"] = tmdbID
	}
	if doubanID != "" {
		payload["doubanid"] = doubanID
	}
	if bangumiID > 0 {
		payload["bangumiid"] = bangumiID
	}
	g.bus.Publish(ctx, domain.EventDownloadAdded, payload)
}

func (g *workflowDownloadGateway) ListTorrents(ctx context.Context, hashes []string, downloaderName string) ([]workflow.DownloadTask, error) {
	if g.dlMgr == nil {
		return nil, errors.New("下载器管理器未初始化")
	}
	items, err := g.dlMgr.ListTorrents(ctx, strings.TrimSpace(downloaderName), downloader.ListFilter{Hashes: hashes})
	if err != nil {
		return nil, err
	}
	out := make([]workflow.DownloadTask, 0, len(items))
	for _, it := range items {
		dlPath := strings.TrimSpace(it.MappedContentPath)
		if dlPath == "" {
			dlPath = strings.TrimSpace(it.ContentPath)
		}
		if dlPath == "" {
			dlPath = strings.TrimSpace(it.MappedSavePath)
		}
		if dlPath == "" {
			dlPath = strings.TrimSpace(it.SavePath)
		}
		out = append(out, workflow.DownloadTask{
			DownloadID: it.Hash,
			Downloader: it.Downloader,
			Path:       dlPath,
			Title:      it.Name,
			Completed:  it.IsCompleted || it.Progress >= 100,
			Progress:   it.Progress,
		})
	}
	return out, nil
}

type workflowSubscribeGateway struct {
	subChain *chain.SubscribeChain
	subRepo  *chain.DBSubscribeRepository
}

var _ workflow.SubscribeGateway = (*workflowSubscribeGateway)(nil)

func (g *workflowSubscribeGateway) Exists(ctx context.Context, media domain.MediaInfo) (bool, error) {
	if g.subRepo == nil {
		return false, nil
	}
	subs, err := g.subRepo.ListAllSubscribes(ctx)
	if err != nil {
		return false, err
	}
	wantSeason := 0
	if media.Type == domain.MediaTypeTV {
		wantSeason = 1
		if media.Season != nil && *media.Season > 0 {
			wantSeason = *media.Season
		}
	}
	for _, sub := range subs {
		if sub == nil {
			continue
		}
		if media.TMDBID > 0 && sub.TMDBID == media.TMDBID {
			if media.Type != domain.MediaTypeTV || sub.Season == wantSeason || sub.Season == 0 {
				return true, nil
			}
		}
		if media.DoubanID != "" && sub.DoubanID == media.DoubanID {
			return true, nil
		}
		if media.BangumiID > 0 && sub.BangumiID == media.BangumiID {
			return true, nil
		}
		if media.Title != "" && strings.EqualFold(strings.TrimSpace(sub.Name), strings.TrimSpace(media.Title)) &&
			(media.Year == "" || sub.Year == media.Year) &&
			(media.Type == "" || sub.Type == media.Type) {
			if media.Type != domain.MediaTypeTV || sub.Season == wantSeason {
				return true, nil
			}
		}
	}
	return false, nil
}

func (g *workflowSubscribeGateway) Add(ctx context.Context, req workflow.SubscribeAddRequest) (*workflow.SubscribeItem, error) {
	if g.subChain == nil {
		return nil, errors.New("订阅链未初始化")
	}
	m := req.Media
	rec := &chain.SubscribeRecord{
		Name:          m.Title,
		Year:          m.Year,
		Type:          domain.NormalizeMediaType(string(m.Type)),
		TMDBID:        m.TMDBID,
		IMDBID:        m.IMDBID,
		DoubanID:      m.DoubanID,
		BangumiID:     m.BangumiID,
		Poster:        m.PosterPath,
		Backdrop:      m.BackdropPath,
		Description:   m.Overview,
		Vote:          m.VoteAverage,
		MediaCategory: m.Category,
		Username:      req.Username,
		State:         chain.SubscribeStateNew,
	}
	if m.Season != nil {
		rec.Season = *m.Season
	} else if rec.Type == domain.MediaTypeTV {
		rec.Season = 1
	}
	if strings.TrimSpace(m.EpisodeGroup) != "" {
		eg := strings.TrimSpace(m.EpisodeGroup)
		rec.EpisodeGroup = &eg
	}
	id, err := g.subChain.AddSubscribe(ctx, rec, true, false)
	if err != nil {
		return nil, err
	}
	return &workflow.SubscribeItem{
		ID:     id,
		Name:   rec.Name,
		Year:   rec.Year,
		Type:   rec.Type,
		Season: m.Season,
		TMDBID: rec.TMDBID,
		State:  rec.State,
	}, nil
}

type workflowMediaGateway struct {
	mediaChain  *chain.MediaChain
	metaAdapter *chain.MetadataAggregatorAdapter
	metaAgg     *metadata.Aggregator
	database    *db.DB
	catMatcher  *metainfo.CategoryMatcher
	libChecker  *dbAndMediaServerLibraryChecker
}

var _ workflow.MediaGateway = (*workflowMediaGateway)(nil)

func (g *workflowMediaGateway) RecognizeByMeta(ctx context.Context, meta *domain.ParsedMedia) (*domain.MediaInfo, error) {
	if g.metaAdapter == nil || meta == nil {
		return nil, nil
	}
	info, err := g.metaAdapter.RecognizeMedia(ctx, meta)
	if err == nil && info != nil && info.Category == "" && g.catMatcher != nil {
		info.Category = g.catMatcher.MatchMediaInfo(info)
	}
	return info, err
}

func (g *workflowMediaGateway) RecognizeByPath(ctx context.Context, filePath string) (*domain.ParsedMedia, *domain.MediaInfo, error) {
	if g.mediaChain == nil {
		return nil, nil, errors.New("媒体识别链未初始化")
	}
	return g.mediaChain.Recognize(ctx, filepath.Base(filePath), "", buildDirChainForFile(filePath, ""), true)
}

func (g *workflowMediaGateway) ScrapeMetadata(_ context.Context, _ workflow.FileItem, _ *domain.ParsedMedia, _ *domain.MediaInfo) error {
	return nil
}

func (g *workflowMediaGateway) MediaExists(ctx context.Context, media *domain.MediaInfo) (*workflow.ExistMediaInfo, error) {
	if media == nil {
		return &workflow.ExistMediaInfo{Exists: false}, nil
	}
	mtype := domain.NormalizeMediaType(string(media.Type))
	// 优先走实时 Emby/Jellyfin + mediaserveritem + 近期整理窗口联合查重，确保完整返回剧集 Seasons 映射
	if g.libChecker != nil {
		sub := &chain.SubscribeRecord{
			Type:   mtype,
			TMDBID: media.TMDBID,
			IMDBID: media.IMDBID,
			Name:   strings.TrimSpace(media.Title),
			Year:   strings.TrimSpace(media.Year),
		}
		pres, err := g.libChecker.CheckLibraryPresence(ctx, sub)
		if err != nil {
			return &workflow.ExistMediaInfo{Exists: false, QueryFailed: true}, err
		}
		if mtype == domain.MediaTypeMovie {
			return &workflow.ExistMediaInfo{Exists: pres.MovieExists}, nil
		}
		if len(pres.SeasonEpisodes) > 0 {
			return &workflow.ExistMediaInfo{
				Exists:  true,
				Seasons: pres.SeasonEpisodes,
			}, nil
		}
		return &workflow.ExistMediaInfo{Exists: false}, nil
	}
	if g.database == nil {
		return &workflow.ExistMediaInfo{Exists: false}, nil
	}
	// 无实时查重器时降级查本地 mediaserveritem 快照（同样解析 seasoninfo 填充 Seasons）
	dbPres, err := g.database.QueryMediaServerPresence(ctx, mtype, media.TMDBID, media.IMDBID, strings.TrimSpace(media.Title), strings.TrimSpace(media.Year))
	if err != nil {
		return &workflow.ExistMediaInfo{Exists: false, QueryFailed: true}, err
	}
	if mtype == domain.MediaTypeMovie {
		return &workflow.ExistMediaInfo{Exists: dbPres.MovieExists}, nil
	}
	if len(dbPres.SeasonEpisodes) > 0 {
		return &workflow.ExistMediaInfo{
			Exists:  true,
			Seasons: dbPres.SeasonEpisodes,
		}, nil
	}
	return &workflow.ExistMediaInfo{Exists: false}, nil
}

func (g *workflowMediaGateway) FetchRanking(ctx context.Context, apiPath string) ([]domain.MediaInfo, error) {
	cleaned := strings.TrimSpace(apiPath)
	if !strings.HasPrefix(cleaned, "/api/v1/") {
		cleaned = "/api/v1/" + strings.TrimLeft(cleaned, "/")
	}
	return g.fetchMediaByCatalogPath(ctx, cleaned)
}

func (g *workflowMediaGateway) FetchCustomAPI(ctx context.Context, safeAPIPath string) ([]domain.MediaInfo, error) {
	return g.fetchMediaByCatalogPath(ctx, safeAPIPath)
}

func (g *workflowMediaGateway) fetchMediaByCatalogPath(ctx context.Context, rawPath string) ([]domain.MediaInfo, error) {
	if g.metaAgg == nil {
		return nil, errors.New("元数据聚合器未初始化")
	}
	u, err := url.Parse(strings.TrimSpace(rawPath))
	if err != nil {
		return nil, err
	}
	p := strings.TrimLeft(u.Path, "/")
	p = strings.TrimPrefix(p, "api/v1/")
	isRecommend := strings.HasPrefix(p, "recommend/")
	source := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(p, "recommend/"), "discover/")))
	q := u.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page <= 0 {
		page = 1
	}
	year, _ := strconv.Atoi(q.Get("year"))
	req := metadata.DiscoverRequest{
		Page:         page,
		Category:     source,
		SortBy:       firstNonEmptyStr(q.Get("sort_by"), q.Get("sort")),
		Genre:        q.Get("with_genres"),
		Networks:     strings.TrimSpace(q.Get("with_networks")),
		Tags:         strings.TrimSpace(q.Get("tags")),
		Language:     q.Get("with_original_language"),
		Year:         year,
		DateGte:      firstNonEmptyStr(q.Get("date_gte"), q.Get("primary_release_date.gte"), q.Get("first_air_date.gte")),
		DateLte:      firstNonEmptyStr(q.Get("date_lte"), q.Get("primary_release_date.lte"), q.Get("first_air_date.lte")),
		VoteAvgGte:   strings.TrimSpace(q.Get("vote_average.gte")),
		VoteCountGte: firstNonEmptyStr(q.Get("vote_count.gte"), q.Get("vote_count")),
		AnimeSeason:  strings.TrimSpace(q.Get("season")),
	}
	switch {
	case strings.HasPrefix(source, "tmdb"):
		req.Sources = []string{metadata.SourceTMDB}
		if strings.Contains(source, "tv") {
			req.MediaType = domain.MediaTypeTV
		} else if strings.Contains(source, "movie") {
			req.MediaType = domain.MediaTypeMovie
		}
		if strings.Contains(source, "trending") {
			req.Category = "trending"
		} else if !isRecommend {
			req.Category = "discover"
		} else {
			req.Category = "popular"
		}
	case strings.HasPrefix(source, "douban"):
		req.Sources = []string{metadata.SourceDouban}
		if strings.Contains(source, "tv") {
			req.MediaType = domain.MediaTypeTV
		} else if strings.Contains(source, "movie") {
			req.MediaType = domain.MediaTypeMovie
		}
		switch source {
		case "douban_showing", "douban_movie_showing":
			req.MediaType = domain.MediaTypeMovie
			req.Category = "movie_showing"
		case "douban_movie_hot":
			req.MediaType = domain.MediaTypeMovie
			req.Category = "movie_hot"
		case "douban_tv_hot":
			req.MediaType = domain.MediaTypeTV
			req.Category = "tv_hot"
		case "douban_tv_animation":
			req.MediaType = domain.MediaTypeTV
			req.Category = "tv_animation"
		case "douban_movie_top250":
			req.MediaType = domain.MediaTypeMovie
			req.Category = "movie_top250"
		default:
			if !isRecommend {
				req.Category = "discover"
			} else {
				req.Category = "popular"
			}
		}
	case strings.HasPrefix(source, "bangumi"):
		req.Sources = []string{metadata.SourceBangumi}
		req.Category = "calendar"
	case strings.HasPrefix(source, "anilist"):
		req.Sources = []string{metadata.SourceAniList}
		req.Category = "trending"
	default:
		if source != "" {
			req.Sources = []string{source}
		}
	}
	var items []metadata.DiscoverItem
	if isRecommend {
		items, err = g.metaAgg.Recommend(ctx, req)
	} else {
		items, err = g.metaAgg.Discover(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	out := make([]domain.MediaInfo, 0, len(items))
	for _, it := range items {
		out = append(out, it.ToMediaInfo())
	}
	return out, nil
}

type workflowStorageGateway struct {
	cloudClient *cloud115.Client
}

var _ workflow.StorageGateway = (*workflowStorageGateway)(nil)

func (g *workflowStorageGateway) GetFileItem(ctx context.Context, storage, dirPath string) (*workflow.FileItem, error) {
	st := strings.ToLower(strings.TrimSpace(storage))
	if st == "" || st == "local" {
		info, err := os.Stat(dirPath)
		if err != nil {
			return nil, err
		}
		typ := "file"
		if info.IsDir() {
			typ = "dir"
		}
		name := info.Name()
		ext := strings.TrimPrefix(filepath.Ext(name), ".")
		return &workflow.FileItem{
			Storage:   "local",
			Type:      typ,
			Path:      dirPath,
			Name:      name,
			Basename:  strings.TrimSuffix(name, filepath.Ext(name)),
			Extension: ext,
			Size:      info.Size(),
		}, nil
	}
	if (st == "u115" || st == "115") && g.cloudClient != nil {
		it, err := g.cloudClient.GetItemStrict(ctx, dirPath)
		if err != nil || it == nil {
			return nil, err
		}
		typ := "file"
		if it.IsDir {
			typ = "dir"
		}
		return &workflow.FileItem{
			Storage:   "u115",
			Type:      typ,
			Path:      it.Path,
			Name:      it.Name,
			Basename:  strings.TrimSuffix(it.Name, path.Ext(it.Name)),
			Extension: strings.TrimPrefix(it.Extension, "."),
			Size:      it.Size,
			FileID:    it.FileID,
			PickCode:  it.PickCode,
		}, nil
	}
	return nil, fmt.Errorf("不支持的存储域: %s", storage)
}

func (g *workflowStorageGateway) ListFiles(ctx context.Context, item workflow.FileItem, recursive bool) ([]workflow.FileItem, error) {
	st := strings.ToLower(strings.TrimSpace(item.Storage))
	if st == "" || st == "local" {
		var out []workflow.FileItem
		err := filepath.WalkDir(item.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if p == item.Path {
				return nil
			}
			if d.IsDir() {
				if !recursive {
					return filepath.SkipDir
				}
				return nil
			}
			info, _ := d.Info()
			var sz int64
			if info != nil {
				sz = info.Size()
			}
			name := d.Name()
			out = append(out, workflow.FileItem{
				Storage:   "local",
				Type:      "file",
				Path:      p,
				Name:      name,
				Basename:  strings.TrimSuffix(name, filepath.Ext(name)),
				Extension: strings.TrimPrefix(filepath.Ext(name), "."),
				Size:      sz,
			})
			return nil
		})
		return out, err
	}
	if (st == "u115" || st == "115") && g.cloudClient != nil {
		var out []workflow.FileItem
		var walkCloud func(cid, dirPath string, depth int) error
		walkCloud = func(cid, dirPath string, depth int) error {
			if depth > 8 || ctx.Err() != nil {
				return ctx.Err()
			}
			entries, err := g.cloudClient.ListDir(ctx, domain.QoSP1Transfer, cid, dirPath)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if e.IsDir {
					if recursive {
						_ = walkCloud(e.FileID, e.Path, depth+1)
					}
					continue
				}
				out = append(out, workflow.FileItem{
					Storage:   "u115",
					Type:      "file",
					Path:      e.Path,
					Name:      e.Name,
					Basename:  strings.TrimSuffix(e.Name, path.Ext(e.Name)),
					Extension: strings.TrimPrefix(e.Extension, "."),
					Size:      e.Size,
					FileID:    e.FileID,
					PickCode:  e.PickCode,
				})
			}
			return nil
		}
		if err := walkCloud(item.FileID, item.Path, 0); err != nil {
			return nil, err
		}
		return out, nil
	}
	return nil, fmt.Errorf("不支持的存储域: %s", item.Storage)
}

func (g *workflowStorageGateway) Exists(ctx context.Context, item workflow.FileItem) (bool, error) {
	st := strings.ToLower(strings.TrimSpace(item.Storage))
	if st == "" || st == "local" {
		_, err := os.Stat(item.Path)
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if (st == "u115" || st == "115") && g.cloudClient != nil {
		it, err := g.cloudClient.GetItemStrict(ctx, item.Path)
		return err == nil && it != nil, nil
	}
	return false, nil
}

type workflowTransferGateway struct {
	database         *db.DB
	transferChain    *chain.TransferChain
	mediaChain       *chain.MediaChain
	recognizer       domain.MediaRecognizer
	catMatcher       *metainfo.CategoryMatcher
	defaultMediaRoot string
}

var _ workflow.TransferGateway = (*workflowTransferGateway)(nil)

func (g *workflowTransferGateway) IsTransferred(ctx context.Context, filePath, _ string) (bool, error) {
	if g.database == nil || strings.TrimSpace(filePath) == "" {
		return false, nil
	}
	var cnt int
	err := g.database.QueryRow(ctx, `SELECT COUNT(1) FROM transferhistory WHERE src = ? AND status = ?`, filePath, true).Scan(&cnt)
	if err != nil {
		return false, nil
	}
	return cnt > 0, nil
}

func (g *workflowTransferGateway) Transfer(ctx context.Context, item workflow.FileItem) error {
	if g.transferChain == nil || g.mediaChain == nil {
		return errors.New("整理链未初始化")
	}
	srcStorage := strings.ToLower(strings.TrimSpace(item.Storage))
	if srcStorage == "" {
		srcStorage = "local"
	}
	parsed, media, err := g.mediaChain.Recognize(ctx, filepath.Base(item.Path), "", buildDirChainForFile(item.Path, ""), true)
	if err != nil && media == nil {
		reason := fmt.Sprintf("工作流整理识别媒体失败：%v", err)
		g.transferChain.RecordBlockedFailure(ctx, chain.TransferTask{
			SrcStorage:      srcStorage,
			SrcPath:         item.Path,
			SrcRemoteFileID: item.FileID,
			SrcPickCode:     item.PickCode,
			DestStorage:     "local",
			Parsed:          parsed,
			FileSize:        item.Size,
		}, reason)
		return err
	}
	if media == nil {
		reason := fmt.Sprintf("无法识别媒体信息: %s", item.Path)
		g.transferChain.RecordBlockedFailure(ctx, chain.TransferTask{
			SrcStorage:      srcStorage,
			SrcPath:         item.Path,
			SrcRemoteFileID: item.FileID,
			SrcPickCode:     item.PickCode,
			DestStorage:     "local",
			Parsed:          parsed,
			FileSize:        item.Size,
		}, reason)
		return errors.New(reason)
	}
	if media.Category == "" && g.catMatcher != nil {
		media.Category = g.catMatcher.MatchMediaInfo(media)
	}
	dirPol := resolveDirectoryRuleForMediaSource(ctx, g.database, item.Path, media.Type, media.Category, g.defaultMediaRoot)
	rel, relErr := buildStandardMediaRelPath(ctx, g.database, g.catMatcher, parsed, media, item.Path)
	if relErr != nil {
		g.transferChain.RecordBlockedFailure(ctx, chain.TransferTask{
			SrcStorage:      srcStorage,
			SrcPath:         item.Path,
			SrcRemoteFileID: item.FileID,
			SrcPickCode:     item.PickCode,
			DestStorage:     dirPol.DestStorage,
			DestRoot:        dirPol.DestRoot,
			Mode:            dirPol.Mode,
			Media:           media,
			Parsed:          parsed,
			FileSize:        item.Size,
		}, fmt.Sprintf("工作流整理路径校验失败：%v", relErr))
		return relErr
	}
	season := 0
	hasSeason := false
	if parsed != nil && parsed.BeginSeason != nil {
		season = *parsed.BeginSeason
		hasSeason = true
	}
	_, err = g.transferChain.Execute(ctx, chain.TransferTask{
		SrcStorage:      srcStorage,
		SrcPath:         item.Path,
		SrcRemoteFileID: item.FileID,
		SrcPickCode:     item.PickCode,
		DestStorage:     dirPol.DestStorage,
		DestRoot:        dirPol.DestRoot,
		StorageSlug:     "u115",
		MediaRelPath:    rel,
		Mode:            dirPol.Mode,
		OverwriteMode:   dirPol.OverwriteMode,
		Media:           media,
		Parsed:          parsed,
		Season:          season,
		HasSeason:       hasSeason,
		Episodes:        extractEpisodesFromParsed(parsed),
		FileSize:        item.Size,
		TransferSource:  "organize",
	})
	return err
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func readRuntimeIntConfig(ctx context.Context, cfgMgr *config.Manager, key string, def int) int {
	if cfgMgr == nil {
		return def
	}
	raw, ok := cfgMgr.GetRuntimeEnv(ctx, key)
	if !ok || raw == nil {
		return def
	}
	switch v := raw.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

func extractStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil
		}
		parts := strings.FieldsFunc(trimmed, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r'
		})
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func parseMediaServerPathMappings(raw any) []mediaserver.PathMapping {
	if raw == nil {
		return nil
	}
	var out []mediaserver.PathMapping
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			switch elem := item.(type) {
			case map[string]any:
				local := firstMapString(elem, "local_prefix", "local", "src", "from")
				remote := firstMapString(elem, "remote_prefix", "remote", "dst", "to")
				if local != "" && remote != "" {
					out = append(out, mediaserver.PathMapping{LocalPrefix: local, RemotePrefix: remote})
				}
			case string:
				if pm, ok := splitColonPathMapping(elem); ok {
					out = append(out, pm)
				}
			}
		}
	case map[string]any:
		for k, val := range v {
			if remote, ok := val.(string); ok && strings.TrimSpace(k) != "" && strings.TrimSpace(remote) != "" {
				out = append(out, mediaserver.PathMapping{
					LocalPrefix:  strings.TrimSpace(k),
					RemotePrefix: strings.TrimSpace(remote),
				})
			}
		}
	case string:
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' || r == ';' }) {
			if pm, ok := splitColonPathMapping(line); ok {
				out = append(out, pm)
			}
		}
	}
	return out
}

func splitColonPathMapping(line string) (mediaserver.PathMapping, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return mediaserver.PathMapping{}, false
	}
	for _, sep := range []string{"=>", "->", ":"} {
		if idx := strings.Index(trimmed, sep); idx > 0 {
			local := strings.TrimSpace(trimmed[:idx])
			remote := strings.TrimSpace(trimmed[idx+len(sep):])
			if local != "" && remote != "" {
				return mediaserver.PathMapping{LocalPrefix: local, RemotePrefix: remote}, true
			}
		}
	}
	return mediaserver.PathMapping{}, false
}

func extractWebhookEventPayload(payload any) (mediaserver.WebhookEvent, bool) {
	switch v := payload.(type) {
	case mediaserver.WebhookEvent:
		return v, true
	case *mediaserver.WebhookEvent:
		if v != nil {
			return *v, true
		}
	}
	return mediaserver.WebhookEvent{}, false
}
