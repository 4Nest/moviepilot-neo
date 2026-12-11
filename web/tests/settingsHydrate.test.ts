import { describe, expect, it } from 'vitest'
import {
  hydrateSettingsForm,
  mergeDownloadersForSave,
  mergeMediaServersForSave,
  mergeNotificationsForSave,
  unwrapSettingValue,
} from '@/features/settings/settingsHydrate'

describe('设置中心存量 systemconfig 自动水合与无损回写', () => {
  it('正确解包 /api/v1/system/setting/{key} 信封并回显全部存量结构化配置', () => {
    const hydrated = hydrateSettingsForm({
      env: {
        PROXY_HOST: 'http://127.0.0.1:7890',
        COOKIECLOUD_HOST: 'https://cc.example.com',
        COOKIECLOUD_KEY: 'ab******yz',
        COOKIECLOUD_PASSWORD: 'pw******99',
        TMDB_IMAGE_DOMAIN: 'image.tmdb.org',
        PLEX_LOCAL_REFRESH: false,
      },
      downloaders: unwrapSettingValue({
        success: true,
        data: {
          value: [
            {
              name: 'qB-Main',
              type: 'qbittorrent',
              default: true,
              enabled: true,
              config: { host: 'http://10.0.0.5:8080', username: 'admin', password: 'qb******88' },
              path_mapping: [['/media/dl', '/downloads']],
            },
            {
              name: 'TR-Backup',
              type: 'transmission',
              enabled: true,
              config: { host: 'http://10.0.0.5:9091', password: 'tr******99' },
            },
          ],
        },
      }),
      mediaServers: unwrapSettingValue({
        success: true,
        data: {
          value: [
            {
              name: 'Emby 主库',
              type: 'emby',
              enabled: true,
              config: { host: 'http://10.0.0.5:8096', apikey: 'em******99' },
            },
          ],
        },
      }),
      storages: unwrapSettingValue({
        success: true,
        data: {
          value: [
            { name: '本地存储', type: 'local', config: {} },
            { name: '115网盘', type: 'u115', config: { access_token: '11******55' } },
          ],
        },
      }),
      u115StrmConfig: unwrapSettingValue({
        success: true,
        data: {
          value: {
            channel_priority: 'openapi_first',
            api_qps: 3,
            downurl_qps: 1,
            strm_output_dir: '/media/strm',
            redirect_base_url: 'http://10.0.0.5:3001/redirect',
            cloudguard_cooldown_min: 30,
            strm_follow_subtitles: false,
            audit_12libs_cron: '0 3 * * *',
          },
        },
      }),
      siteNetwork: {
        auth_primary_site: 'mteam',
        auth_backup_site: 'audiences',
        cookiecloud_only_on_invalid: false,
        sentinel_fail_threshold: 5,
      },
      mountedLocalDiskDeleteEmptyDirs: false,
      transferMediaInfoProbe: true,
      searchStrategy: {
        search_early_stop: false,
        search_timeout_sec: 40,
      },
      filterSubscribeStrategy: {
        subscribe_mode: 'rss',
        subscribe_rss_interval: 15,
        subscribe_search_concurrency: 6,
        subscribe_search_timeout: 60,
        default_sub_rule_group: '番剧优选',
        best_version_rule_group: '4K 洗版',
        subscribe_search_schedule: false,
        subscribe_local_check: false,
        first_download_backfill: false,
      },
      extModelConfig: unwrapSettingValue({
        success: true,
        data: {
          value: {
            mode: 'shadow_compare',
            endpoint: 'http://10.0.0.8:8765',
            token: 'ts******lm',
            confidence_threshold: 0.88,
          },
        },
      }),
      notifications: unwrapSettingValue({
        success: true,
        data: {
          value: [
            {
              name: 'TG 通知',
              type: 'telegram',
              enabled: true,
              config: { TELEGRAM_TOKEN: '12******EN', TELEGRAM_CHAT_ID: '10086', TELEGRAM_RICH_MESSAGE: true },
            },
          ],
        },
      }),
    })

    expect(hydrated.patch.qb_host).toBe('http://10.0.0.5:8080')
    expect(hydrated.patch.qb_path_mapping).toBe('/media/dl:/downloads')
    expect(hydrated.patch.emby_host).toBe('http://10.0.0.5:8096')
    expect(hydrated.patch.proxy_host).toBe('http://127.0.0.1:7890')
    expect(hydrated.patch.cookiecloud_key).toBe('ab******yz')
    expect(hydrated.patch.cookiecloud_password).toBe('pw******99')
    expect(hydrated.patch.plex_local_refresh).toBe(false)
    expect(hydrated.patch.u115_channel_priority).toBe('openapi_first')
    expect(hydrated.patch.redirect_base_url).toBe('http://10.0.0.5:3001/redirect')
    expect(hydrated.patch.cloudguard_cooldown_min).toBe(30)
    expect(hydrated.patch.strm_follow_subtitles).toBe(false)
    expect(hydrated.patch.audit_12libs_cron).toBe('0 3 * * *')
    expect(hydrated.patch.auth_primary_site).toBe('mteam')
    expect(hydrated.patch.sentinel_fail_threshold).toBe(5)
    expect(hydrated.patch.mounted_delete_empty_dirs).toBe(false)
    expect(hydrated.patch.transfer_mediainfo_probe).toBe(true)
    expect(hydrated.patch.search_early_stop).toBe(false)
    expect(hydrated.patch.search_timeout_sec).toBe(40)
    expect(hydrated.patch.subscribe_mode).toBe('rss')
    expect(hydrated.patch.subscribe_search_concurrency).toBe(6)
    expect(hydrated.patch.default_sub_rule_group).toBe('番剧优选')
    expect(hydrated.patch.tslm_mode).toBe('shadow_compare')
    expect(hydrated.patch.tslm_endpoint).toBe('http://10.0.0.8:8765')
    expect(hydrated.patch.tslm_token).toBe('ts******lm')
    expect(hydrated.patch.tg_bot_token).toBe('12******EN')
    expect(hydrated.patch.tg_chat_id).toBe('10086')

    expect(hydrated.downloaderBadges).toHaveLength(2)
    expect(hydrated.mediaServerBadges).toHaveLength(1)
    expect(hydrated.storageBadges).toHaveLength(2)
    expect(hydrated.notificationBadges).toHaveLength(1)
  })

  it('无损回写数组配置时保留多实例与全部掩码密码', () => {
    const origDl = [
      { name: 'qB-Main', type: 'qbittorrent', default: true, config: { host: 'http://10.0.0.5:8080', password: 'qb******88' } },
      { name: 'TR-Backup', type: 'transmission', config: { host: 'http://10.0.0.5:9091', password: 'tr******99' } },
    ]
    const nextDl = mergeDownloadersForSave(origDl, 'http://10.0.0.6:8080', '/a:/b')
    expect(nextDl).toHaveLength(2)
    expect(nextDl[0].config.host).toBe('http://10.0.0.6:8080')
    expect(nextDl[0].config.password).toBe('qb******88')
    expect(nextDl[0].path_mapping).toEqual([['/a', '/b']])
    expect(nextDl[1].config.password).toBe('tr******99')

    const origMs = [{ name: 'Emby', type: 'emby', enabled: true, config: { host: 'http://10.0.0.5:8096', apikey: 'em******99' } }]
    const nextMs = mergeMediaServersForSave(origMs, 'http://10.0.0.6:8096')
    expect(nextMs[0].config.host).toBe('http://10.0.0.6:8096')
    expect(nextMs[0].config.apikey).toBe('em******99')

    const origNotif = [
      { name: 'TG', type: 'telegram', enabled: true, config: { TELEGRAM_TOKEN: '12******EN', TELEGRAM_CHAT_ID: '10086' } },
      { name: 'WeCom', type: 'wechat', enabled: true, config: { WECHAT_APP_SECRET: 'wc******99' } },
    ]
    const nextNotif = mergeNotificationsForSave(origNotif, '12******EN', '20001', true)
    expect(nextNotif).toHaveLength(2)
    expect(nextNotif[0].config.TELEGRAM_TOKEN).toBe('12******EN')
    expect(nextNotif[0].config.TELEGRAM_CHAT_ID).toBe('20001')
    expect(nextNotif[1].config.WECHAT_APP_SECRET).toBe('wc******99')
  })
})
