package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestPostSeasonYear_TheGrandLord2023Vs2019(t *testing.T) {
	// 复现核心真实反例：The Grand Lord S01E102 2023
	// TMDB 上 2019 旧版 2D (#102008, 12 集) en-US 主标题就是 "The Grand Lord"，
	// 而 2023 新版 3D 年番 (#226045, 104+ 集) en-US 主标题是 "The Great Ruler"，"The Grand Lord" 位于 alternative_titles。
	// 引擎严禁因 E102 >= 20 抹平 2019 vs 2023 年份差距并早停，必须命中 2023 年番 #226045。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		lang := r.URL.Query().Get("language")
		switch r.URL.Path {
		case "/3/search/tv":
			if lang == "en-US" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 226045, "name": "The Great Ruler", "original_name": "大主宰", "first_air_date": "2023-06-30", "poster_path": "/p226045.jpg", "vote_count": 11},
						{"id": 102008, "name": "The Grand Lord", "original_name": "大主宰", "first_air_date": "2019-08-08", "poster_path": "/p102008.jpg", "vote_count": 2},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 226045, "name": "大主宰", "original_name": "大主宰", "first_air_date": "2023-06-30", "poster_path": "/p226045.jpg", "vote_count": 11},
					{"id": 102008, "name": "大主宰", "original_name": "大主宰", "first_air_date": "2019-08-08", "poster_path": "/p102008.jpg", "vote_count": 2},
				},
			})
		case "/3/tv/226045/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"iso_3166_1": "US", "title": "The Grand Lord"},
					{"iso_3166_1": "CN", "title": "大主宰 年番"},
				},
			})
		case "/3/tv/102008/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"iso_3166_1": "US", "title": "The Grand Lord"},
				},
			})
		case "/3/tv/226045":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 226045, "name": "大主宰", "original_name": "大主宰", "first_air_date": "2023-06-30",
				"poster_path": "/p226045.jpg", "vote_count": 11,
				"number_of_seasons": 1, "number_of_episodes": 104,
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2023-06-30", "episode_count": 157}},
				"alternative_titles": map[string]any{
					"results": []map[string]any{{"iso_3166_1": "US", "title": "The Grand Lord"}},
				},
				"translations": map[string]any{
					"translations": []map[string]any{{"iso_639_1": "en", "data": map[string]any{"name": "The Great Ruler"}}},
				},
			})
		case "/3/tv/102008":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 102008, "name": "大主宰", "original_name": "大主宰", "first_air_date": "2019-08-08",
				"poster_path": "/p102008.jpg", "vote_count": 2,
				"number_of_seasons": 1, "number_of_episodes": 12,
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2019-08-08", "episode_count": 12}},
				"alternative_titles": map[string]any{
					"results": []map[string]any{{"iso_3166_1": "US", "title": "The Grand Lord"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:         "The Grand Lord",
		ENName:        "The Grand Lord",
		Year:          "2023",
		Season:        1,
		Episode:       102,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("The Grand Lord S01E102 2023 识别失败: err=%v res=%+v", err, res)
	}
	if res.Media.TMDBID != 226045 || res.Media.Year != "2023" {
		t.Fatalf("期望命中 2023 3D 年番 #226045，实际命中 #%d (%s %s)", res.Media.TMDBID, res.Media.Title, res.Media.Year)
	}
}

func TestPostSeasonYear_ExplicitSeasonNeverDowngradesToMovie(t *testing.T) {
	// 复现真实反例：Light of Dawn S01 2025（含季号 S01），绝不可通过 /search/multi 退化误识为同名/同副标题电影《生日快乐 (2025) #1303034》
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query().Get("query")
		switch r.URL.Path {
		case "/3/search/tv":
			if strings.EqualFold(q, "Light Of Dawn") || q == "人之初" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 258492, "name": "人之初", "original_name": "人之初", "first_air_date": "2025-12-27", "poster_path": "/p258492.jpg", "vote_count": 5},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/3/search/multi":
			t.Errorf("显式带季号 S01 的 TV 查询严禁触发 /search/multi 引入电影污染")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 1303034, "media_type": "movie", "title": "生日快乐", "original_title": "Happy Birthday", "release_date": "2025-05-01", "poster_path": "/p1303034.jpg", "vote_count": 70},
				},
			})
		case "/3/tv/258492/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"iso_3166_1": "US", "title": "Light of Dawn"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})

	// 场景 1：正常匹配到《人之初》TV #258492
	best, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title:          "Light Of Dawn",
		ENName:         "Light Of Dawn",
		SubtitleCNName: "人之初",
		Year:           "2025",
		Season:         1,
		MediaType:      domain.MediaTypeTV,
		RecognizeMode:  true,
	})
	if err != nil || best == nil || best.TMDBID != 258492 || best.Type != domain.MediaTypeTV {
		t.Fatalf("期望命中 TV #258492 人之初，实际 best=%+v err=%v", best, err)
	}

	// 场景 2：即使 TV 搜空，带 S01 的剧集也绝不可回退 /search/multi 错认成电影《生日快乐》
	miss, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title:         "生日快乐",
		CNName:        "生日快乐",
		Year:          "2025",
		Season:        1,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if miss != nil {
		t.Fatalf("带显式 S01 的 TV 查询未搜到 TV 时不得降级返回电影，实际=%+v", miss)
	}
}

func TestPostSeasonYear_NonASCIILatinTitlesAndOshiNoKoAndPokemon(t *testing.T) {
	// 覆盖 3 个因 isASCII() 误杀与固定 15 年跨度导致的线上真实故障：
	// 1. Oshi no Ko S03E11 2026: en-US 标题含中文书名号 "【OSHI NO KO】" (#203737 动画正主) vs "OSHINOKO" (#244377 真人剧 1季8集)
	// 2. Pokémon S24 2020: 含重音字母 é + S24 长寿番跨度 23 年 (#60572 1997) vs 短篇衍生 (#132636 2021)
	// 3. An Observation Log of My Fiancée ... S01 2026: 含重音字母 é，必须走 en-US 命中 #288590
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := strings.ToLower(r.URL.Query().Get("query"))
		lang := r.URL.Query().Get("language")
		switch r.URL.Path {
		case "/3/search/tv":
			switch {
			case strings.Contains(q, "oshi no ko"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 244377, "name": "OSHINOKO", "original_name": "【推しの子】", "first_air_date": "2024-11-28", "poster_path": "/p244377.jpg", "vote_count": 22},
							{"id": 203737, "name": "【OSHI NO KO】", "original_name": "【推しの子】", "first_air_date": "2023-04-12", "poster_path": "/p203737.jpg", "vote_count": 371},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 244377, "name": "【我推的孩子】", "original_name": "【推しの子】", "first_air_date": "2024-11-28", "poster_path": "/p244377.jpg", "vote_count": 22},
						{"id": 203737, "name": "【我推的孩子】", "original_name": "【推しの子】", "first_air_date": "2023-04-12", "poster_path": "/p203737.jpg", "vote_count": 371},
					},
				})
			case strings.Contains(q, "pok"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 60572, "name": "Pokémon", "original_name": "ポケットモンスター", "first_air_date": "1997-04-01", "poster_path": "/p60572.jpg", "vote_count": 1900},
							{"id": 132636, "name": "Pokémon Evolutions", "original_name": "Pokémon Evolutions", "first_air_date": "2021-09-09", "poster_path": "/p132636.jpg", "vote_count": 55},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 60572, "name": "宝可梦", "original_name": "ポケットモンスター", "first_air_date": "1997-04-01", "poster_path": "/p60572.jpg", "vote_count": 1900},
						{"id": 132636, "name": "宝可梦 进化", "original_name": "Pokémon Evolutions", "first_air_date": "2021-09-09", "poster_path": "/p132636.jpg", "vote_count": 55},
					},
				})
			case strings.Contains(q, "observation log"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 288590, "name": "An Observation Log of My Fiancée Who Calls Herself a Villainess", "original_name": "自称悪役令嬢な婚約者の観察記録。", "first_air_date": "2026-04-06", "poster_path": "/p288590.jpg", "vote_count": 30},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 288590, "name": "自称恶役大小姐的婚约者观察记录。", "original_name": "自称悪役令嬢な婚約者の観察記録。", "first_air_date": "2026-04-06", "poster_path": "/p288590.jpg", "vote_count": 30},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
			}
		case "/3/tv/203737":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 203737, "name": "【我推的孩子】", "original_name": "【推しの子】", "first_air_date": "2023-04-12",
				"number_of_seasons": 1, "number_of_episodes": 35, "vote_count": 371, "poster_path": "/p203737.jpg",
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2023-04-12", "episode_count": 35}},
			})
		case "/3/tv/244377":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 244377, "name": "【我推的孩子】", "original_name": "【推しの子】", "first_air_date": "2024-11-28",
				"number_of_seasons": 1, "number_of_episodes": 8, "vote_count": 22, "poster_path": "/p244377.jpg",
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2024-11-28", "episode_count": 8}},
			})
		case "/3/tv/60572":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 60572, "name": "宝可梦", "original_name": "ポケットモンスター", "first_air_date": "1997-04-01",
				"number_of_seasons": 25, "number_of_episodes": 1230, "vote_count": 1900, "poster_path": "/p60572.jpg",
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "1997-04-01", "episode_count": 82},
					{"season_number": 24, "air_date": "2020-12-04", "episode_count": 42},
				},
			})
		case "/3/tv/132636":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 132636, "name": "宝可梦 进化", "original_name": "Pokémon Evolutions", "first_air_date": "2021-09-09",
				"number_of_seasons": 1, "number_of_episodes": 8, "vote_count": 55, "poster_path": "/p132636.jpg",
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2021-09-09", "episode_count": 8}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})

	// 1. Oshi no Ko S03E11 2026 -> 动画正主 #203737（非真人剧 #244377）
	b1, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title: "Oshi No Ko", ENName: "Oshi No Ko", Year: "2026", Season: 3, Episode: 11,
		MediaType: domain.MediaTypeTV, RecognizeMode: true,
	})
	if err != nil || b1 == nil || b1.TMDBID != 203737 {
		t.Fatalf("Oshi no Ko S03E11 2026 期望命中动画 #203737，实际=%+v err=%v", b1, err)
	}

	// 2. Pokémon S24 2020 -> 宝可梦 #60572（非 2021 短篇 #132636）
	b2, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title: "Pokémon", ENName: "Pokémon", Year: "2020", Season: 24,
		MediaType: domain.MediaTypeTV, RecognizeMode: true,
	})
	if err != nil || b2 == nil || b2.TMDBID != 60572 {
		t.Fatalf("Pokémon S24 2020 期望命中长寿主条目 #60572，实际=%+v err=%v", b2, err)
	}

	// 3. An Observation Log of My Fiancée ... S01 2026 -> #288590
	b3, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title: "An Observation Log Of My Fiancée Who Calls Herself A Villainess",
		ENName: "An Observation Log Of My Fiancée Who Calls Herself A Villainess",
		Year: "2026", Season: 1, MediaType: domain.MediaTypeTV, RecognizeMode: true,
	})
	if err != nil || b3 == nil || b3.TMDBID != 288590 {
		t.Fatalf("含重音字母 é 标题期望命中 #288590，实际=%+v err=%v", b3, err)
	}
}

func TestPostSeasonYear_S01LongDramaNotHijackedByOldShows(t *testing.T) {
	// 覆盖 4 个因 episode >= 20 抹平年份差距 & 英文词在 zh-CN 早停导致的线上真实错识案例：
	// 1. Blood River S01E35 2025 -> #261663《暗河传》(2025, 38集) 而非 #214291 Blood River (2024, 4集)
	// 2. The Mystic Nine S01E30 2026 -> #271016《九门》(2026, 30集) 而非 #67868《老九门》(2016, 48集)
	// 3. Uncle S01E27 2025 -> #277052《老舅》(2025, 27集) 而非 #62019《废柴舅舅》(2014, 19集, 58 votes)
	// 4. In Search of the Supernatural S01E24 2026 -> #233291《搜神记》(2026, 24集) 而非 #79513《环球探秘之旅》(2018)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := strings.ToLower(r.URL.Query().Get("query"))
		lang := r.URL.Query().Get("language")
		switch r.URL.Path {
		case "/3/search/tv":
			switch {
			case strings.Contains(q, "blood river"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 214291, "name": "Blood River", "original_name": "Blood River", "first_air_date": "2024-03-01", "poster_path": "/p214291.jpg", "vote_count": 5},
							{"id": 261663, "name": "Blood River", "original_name": "暗河传", "first_air_date": "2025-10-20", "poster_path": "/p261663.jpg", "vote_count": 34},
						},
					})
					return
				}
				// zh-CN 下冷门外剧回退原名 "Blood River"，而正主显示中文 "暗河传"
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 214291, "name": "Blood River", "original_name": "Blood River", "first_air_date": "2024-03-01", "poster_path": "/p214291.jpg", "vote_count": 5},
						{"id": 261663, "name": "暗河传", "original_name": "暗河传", "first_air_date": "2025-10-20", "poster_path": "/p261663.jpg", "vote_count": 34},
					},
				})
			case strings.Contains(q, "mystic nine"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 67868, "name": "The Mystic Nine", "original_name": "老九门", "first_air_date": "2016-07-04", "poster_path": "/p67868.jpg", "vote_count": 18},
							{"id": 271016, "name": "Mystic Nine", "original_name": "九门", "first_air_date": "2026-05-01", "poster_path": "/p271016.jpg", "vote_count": 11},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 67868, "name": "老九门", "original_name": "老九门", "first_air_date": "2016-07-04", "poster_path": "/p67868.jpg", "vote_count": 18},
						{"id": 271016, "name": "九门", "original_name": "九门", "first_air_date": "2026-05-01", "poster_path": "/p271016.jpg", "vote_count": 11},
					},
				})
			case q == "uncle":
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 62019, "name": "Uncle", "original_name": "Uncle", "first_air_date": "2014-01-13", "poster_path": "/p62019.jpg", "vote_count": 58},
							{"id": 277052, "name": "Uncle", "original_name": "老舅", "first_air_date": "2025-12-01", "poster_path": "/p277052.jpg", "vote_count": 5},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 62019, "name": "废柴舅舅", "original_name": "Uncle", "first_air_date": "2014-01-13", "poster_path": "/p62019.jpg", "vote_count": 58},
						{"id": 277052, "name": "老舅", "original_name": "老舅", "first_air_date": "2025-12-01", "poster_path": "/p277052.jpg", "vote_count": 5},
					},
				})
			case strings.Contains(q, "in search"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 79513, "name": "In Search Of", "original_name": "In Search Of", "first_air_date": "2018-07-20", "poster_path": "/p79513.jpg", "vote_count": 8},
							{"id": 233291, "name": "In Search of Gods", "original_name": "搜神记", "first_air_date": "2026-01-01", "poster_path": "/p233291.jpg", "vote_count": 3},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 79513, "name": "环球探秘之旅", "original_name": "In Search Of", "first_air_date": "2018-07-20", "poster_path": "/p79513.jpg", "vote_count": 8},
						{"id": 233291, "name": "搜神记", "original_name": "搜神记", "first_air_date": "2026-01-01", "poster_path": "/p233291.jpg", "vote_count": 3},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
			}
		case "/3/tv/271016/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"iso_3166_1": "US", "title": "The Mystic Nine\u200c"}},
			})
		case "/3/tv/233291/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"iso_3166_1": "US", "title": "In Search of the Supernatural"}},
			})
		case "/3/tv/261663":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 261663, "name": "暗河传", "first_air_date": "2025-10-20", "number_of_seasons": 1, "number_of_episodes": 38})
		case "/3/tv/214291":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 214291, "name": "Blood River", "first_air_date": "2024-03-01", "number_of_seasons": 1, "number_of_episodes": 4})
		case "/3/tv/277052":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 277052, "name": "老舅", "first_air_date": "2025-12-01", "number_of_seasons": 1, "number_of_episodes": 27})
		case "/3/tv/62019":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 62019, "name": "废柴舅舅", "first_air_date": "2014-01-13", "number_of_seasons": 3, "number_of_episodes": 19})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})

	checks := []struct {
		name   string
		q      ScrapeQuery
		wantID int
	}{
		{
			name: "Blood River S01E35 2025 -> 暗河传 #261663",
			q: ScrapeQuery{
				Title: "Blood River", ENName: "Blood River", Year: "2025", Season: 1, Episode: 35,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 261663,
		},
		{
			name: "The Mystic Nine S01E30 2026 -> 九门 #271016",
			q: ScrapeQuery{
				Title: "The Mystic Nine", ENName: "The Mystic Nine", Year: "2026", Season: 1, Episode: 30,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 271016,
		},
		{
			name: "Uncle S01E27 2025 -> 老舅 #277052",
			q: ScrapeQuery{
				Title: "Uncle", ENName: "Uncle", Year: "2025", Season: 1, Episode: 27,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 277052,
		},
		{
			name: "In Search of the Supernatural S01E24 2026 -> 搜神记 #233291",
			q: ScrapeQuery{
				Title: "In Search Of The Supernatural", ENName: "In Search Of The Supernatural", Year: "2026", Season: 1, Episode: 24,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 233291,
		},
	}

	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			best, err := agg.resolveBestTMDBCandidate(context.Background(), c.q)
			if err != nil || best == nil || best.TMDBID != c.wantID {
				t.Fatalf("期望 #%d，实际=%+v err=%v", c.wantID, best, err)
			}
		})
	}
}

func TestPostSeasonYear_SequelSeasonStructuralDisambiguation(t *testing.T) {
	// 覆盖 5 个 S02+ 后置年份与同名多季结构消歧真实案例：
	// 1. Martial Universe S06E12 2025 -> #87007 武动乾坤动画 (8季, S06=2025) vs #73078 真人剧 (2季)
	// 2. The Outcast S06E26 2026 -> #67063 一人之下 (6季, S06=2026, 94集) vs #63224 离亲叛众 (1季, 2集)
	// 3. Eternal Brotherhood S02E51 2025 -> #153869 紫川动画 (3季, S02=2025, 94集) vs #247590 真人剧 (2季, 48集)
	// 4. Azur Lane Bisoku Zenshin S02 2026 -> #109805 碧蓝航线：微速前行！(2季, S02=2026) vs #91455 碧蓝航线 (1季, 12集)
	// 5. Soul Land II: The Unrivaled Tang E156 2023 -> #228429 斗罗大陆Ⅱ绝世唐门 (2023) vs #76572 斗罗大陆 (2018)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := strings.ToLower(r.URL.Query().Get("query"))
		lang := r.URL.Query().Get("language")
		switch r.URL.Path {
		case "/3/search/tv":
			switch {
			case strings.Contains(q, "martial universe"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 73078, "name": "Martial Universe", "original_name": "武动乾坤", "first_air_date": "2018-08-07", "poster_path": "/p73078.jpg", "vote_count": 19},
						{"id": 87007, "name": "Martial Universe", "original_name": "武动乾坤", "first_air_date": "2019-01-27", "poster_path": "/p87007.jpg", "vote_count": 15},
					},
				})
			case strings.Contains(q, "the outcast"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 63224, "name": "The Outcast", "original_name": "The Outcast", "first_air_date": "2015-07-12", "poster_path": "/p63224.jpg", "vote_count": 16},
							{"id": 67063, "name": "Hitori No Shita - The Outcast", "original_name": "一人之下", "first_air_date": "2016-07-08", "poster_path": "/p67063.jpg", "vote_count": 63},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 63224, "name": "离亲叛众", "original_name": "The Outcast", "first_air_date": "2015-07-12", "poster_path": "/p63224.jpg", "vote_count": 16},
						{"id": 67063, "name": "一人之下", "original_name": "一人之下", "first_air_date": "2016-07-08", "poster_path": "/p67063.jpg", "vote_count": 63},
					},
				})
			case strings.Contains(q, "eternal brotherhood"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 247590, "name": "Eternal Brotherhood", "original_name": "紫川", "first_air_date": "2024-02-27", "poster_path": "/p247590.jpg", "vote_count": 3},
							{"id": 153869, "name": "Purple River", "original_name": "紫川", "first_air_date": "2021-12-21", "poster_path": "/p153869.jpg", "vote_count": 3},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 247590, "name": "紫川", "original_name": "紫川", "first_air_date": "2024-02-27", "poster_path": "/p247590.jpg", "vote_count": 3},
						{"id": 153869, "name": "紫川", "original_name": "紫川", "first_air_date": "2021-12-21", "poster_path": "/p153869.jpg", "vote_count": 3},
					},
				})
			case q == "azur lane":
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 91455, "name": "Azur Lane", "original_name": "アズールレーン", "first_air_date": "2019-10-03", "poster_path": "/p91455.jpg", "vote_count": 102},
							{"id": 109805, "name": "Anime AzurLane: Slow Ahead!", "original_name": "アズールレーン びそくぜんしんっ！", "first_air_date": "2021-01-12", "poster_path": "/p109805.jpg", "vote_count": 18},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 91455, "name": "碧蓝航线", "original_name": "アズールレーン", "first_air_date": "2019-10-03", "poster_path": "/p91455.jpg", "vote_count": 102},
						{"id": 109805, "name": "碧蓝航线：微速前行！", "original_name": "アズールレーン びそくぜんしんっ！", "first_air_date": "2021-01-12", "poster_path": "/p109805.jpg", "vote_count": 18},
					},
				})
			case strings.Contains(q, "soul land"):
				if lang == "en-US" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"results": []map[string]any{
							{"id": 76572, "name": "Soul Land", "original_name": "斗罗大陆", "first_air_date": "2018-01-20", "poster_path": "/p76572.jpg", "vote_count": 61},
							{"id": 228429, "name": "Soul Land 2: The Peerless Tang Clan", "original_name": "斗罗大陆Ⅱ绝世唐门", "first_air_date": "2023-06-24", "poster_path": "/p228429.jpg", "vote_count": 17},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 76572, "name": "斗罗大陆", "original_name": "斗罗大陆", "first_air_date": "2018-01-20", "poster_path": "/p76572.jpg", "vote_count": 61},
						{"id": 228429, "name": "斗罗大陆Ⅱ绝世唐门", "original_name": "斗罗大陆Ⅱ绝世唐门", "first_air_date": "2023-06-24", "poster_path": "/p228429.jpg", "vote_count": 17},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
			}
		case "/3/tv/87007":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 87007, "name": "武动乾坤", "first_air_date": "2019-01-27",
				"number_of_seasons": 8, "number_of_episodes": 96,
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2019-01-27", "episode_count": 12},
					{"season_number": 6, "air_date": "2025-07-01", "episode_count": 12},
				},
			})
		case "/3/tv/73078":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 73078, "name": "武动乾坤", "first_air_date": "2018-08-07",
				"number_of_seasons": 2, "number_of_episodes": 60,
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2018-08-07", "episode_count": 40},
					{"season_number": 2, "air_date": "2018-10-11", "episode_count": 20},
				},
			})
		case "/3/tv/67063":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 67063, "name": "一人之下", "first_air_date": "2016-07-08",
				"number_of_seasons": 6, "number_of_episodes": 94,
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2016-07-08", "episode_count": 12},
					{"season_number": 6, "air_date": "2026-01-02", "episode_count": 26},
				},
			})
		case "/3/tv/63224":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 63224, "name": "离亲叛众", "first_air_date": "2015-07-12",
				"number_of_seasons": 1, "number_of_episodes": 2,
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2015-07-12", "episode_count": 2}},
			})
		case "/3/tv/153869/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"iso_3166_1": "US", "title": "Eternal Brotherhood"}},
			})
		case "/3/tv/153869":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 153869, "name": "紫川", "first_air_date": "2021-12-21",
				"number_of_seasons": 3, "number_of_episodes": 94,
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2021-12-21", "episode_count": 42},
					{"season_number": 2, "air_date": "2025-07-01", "episode_count": 52},
				},
				"alternative_titles": map[string]any{
					"results": []map[string]any{{"iso_3166_1": "US", "title": "Eternal Brotherhood"}},
				},
			})
		case "/3/tv/247590":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 247590, "name": "紫川", "first_air_date": "2024-02-27",
				"number_of_seasons": 2, "number_of_episodes": 48,
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2024-02-27", "episode_count": 24},
					{"season_number": 2, "air_date": "2025-05-30", "episode_count": 24},
				},
			})
		case "/3/tv/109805/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"iso_3166_1": "US", "title": "Azur Lane: Bisoku Zenshin!"}},
			})
		case "/3/tv/109805":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 109805, "name": "碧蓝航线：微速前行！", "first_air_date": "2021-01-12",
				"number_of_seasons": 2, "number_of_episodes": 24,
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2021-01-12", "episode_count": 12},
					{"season_number": 2, "air_date": "2026-07-01", "episode_count": 12},
				},
			})
		case "/3/tv/91455":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 91455, "name": "碧蓝航线", "first_air_date": "2019-10-03",
				"number_of_seasons": 1, "number_of_episodes": 12,
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2019-10-03", "episode_count": 12}},
			})
		case "/3/tv/228429/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"iso_3166_1": "US", "title": "Soul Land II: The Unrivaled Tang"}},
			})
		case "/3/tv/228429":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 228429, "name": "斗罗大陆Ⅱ绝世唐门", "first_air_date": "2023-06-24",
				"number_of_seasons": 1, "number_of_episodes": 182,
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2023-06-24", "episode_count": 182}},
			})
		case "/3/tv/76572":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 76572, "name": "斗罗大陆", "first_air_date": "2018-01-20",
				"number_of_seasons": 1, "number_of_episodes": 264,
				"seasons": []map[string]any{{"season_number": 1, "air_date": "2018-01-20", "episode_count": 264}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})

	checks := []struct {
		name   string
		q      ScrapeQuery
		wantID int
	}{
		{
			name: "Martial Universe S06E12 2025 -> 武动乾坤动画 #87007",
			q: ScrapeQuery{
				Title: "Martial Universe", ENName: "Martial Universe", Year: "2025", Season: 6, Episode: 12,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 87007,
		},
		{
			name: "The Outcast S06E26 2026 -> 一人之下 #67063",
			q: ScrapeQuery{
				Title: "The Outcast", ENName: "The Outcast", Year: "2026", Season: 6, Episode: 26,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 67063,
		},
		{
			name: "Eternal Brotherhood S02E51 2025 -> 紫川动画 #153869",
			q: ScrapeQuery{
				Title: "Eternal Brotherhood", ENName: "Eternal Brotherhood", Year: "2025", Season: 2, Episode: 51,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 153869,
		},
		{
			name: "Azur Lane Bisoku Zenshin S02 2026 -> 微速前行 #109805",
			q: ScrapeQuery{
				Title: "Azur Lane Bisoku Zenshin", ENName: "Azur Lane Bisoku Zenshin", Year: "2026", Season: 2,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 109805,
		},
		{
			name: "Soul Land II: The Unrivaled Tang E156 2023 -> 绝世唐门 #228429",
			q: ScrapeQuery{
				Title: "Soul Land II: The Unrivaled Tang", ENName: "Soul Land II: The Unrivaled Tang", Year: "2023", Season: 1, Episode: 156,
				MediaType: domain.MediaTypeTV, RecognizeMode: true,
			},
			wantID: 228429,
		},
	}

	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			best, err := agg.resolveBestTMDBCandidate(context.Background(), c.q)
			if err != nil || best == nil || best.TMDBID != c.wantID {
				t.Fatalf("期望 #%d，实际=%+v err=%v", c.wantID, best, err)
			}
		})
	}
}

func TestPostSeasonYear_CrossYearLongAnimeAndSequelRetention(t *testing.T) {
	// 验证跨年长番（S01E56 2026 / S01E1180 2026）与标准续季（Aoashi S02 2026 / ReZero S04 2026 / Fights Break Sphere S05 2022）持续稳健得分
	cases := []struct {
		name      string
		item      DiscoverItem
		kw        string
		wantYear  int
		season    int
		episode   int
		minTotal  float64
	}{
		{
			name:     "Aoashi S02E11 2026 -> 首播 2022",
			item:     DiscoverItem{TMDBID: 126437, Type: domain.MediaTypeTV, Title: "青之芦苇", EnTitle: "Aoashi", Year: "2022", VoteCount: 150, PosterPath: "/p.jpg"},
			kw:       "Aoashi",
			wantYear: 2026, season: 2, episode: 11, minTotal: 30,
		},
		{
			name:     "Re Zero S04 2026 -> 首播 2016",
			item:     DiscoverItem{TMDBID: 65942, Type: domain.MediaTypeTV, Title: "Re：从零开始的异世界生活", EnTitle: "Re:ZERO", AltTitles: []string{"Re Zero kara Hajimeru Isekai Seikatsu"}, Year: "2016", VoteCount: 1200, PosterPath: "/p.jpg"},
			kw:       "Re Zero kara Hajimeru Isekai Seikatsu",
			wantYear: 2026, season: 4, episode: 0, minTotal: 30,
		},
		{
			name:     "Fights Break Sphere S05 2022 -> 首播 2017",
			item:     DiscoverItem{TMDBID: 79481, Type: domain.MediaTypeTV, Title: "斗破苍穹", EnTitle: "Fights Break Sphere", Year: "2017", VoteCount: 80, PosterPath: "/p.jpg"},
			kw:       "Fights Break Sphere",
			wantYear: 2022, season: 5, episode: 0, minTotal: 30,
		},
		{
			name:     "Kusuriya no Hitorigoto S01E56 2026 -> 首播 2023",
			item:     DiscoverItem{TMDBID: 220542, Type: domain.MediaTypeTV, Title: "药屋少女的呢喃", AltTitles: []string{"Kusuriya no Hitorigoto"}, Year: "2023", VoteCount: 728, PosterPath: "/p.jpg"},
			kw:       "Kusuriya no Hitorigoto",
			wantYear: 2026, season: 1, episode: 56, minTotal: 30,
		},
		{
			name:     "One Piece S01E1180 2026 -> 首播 1999",
			item:     DiscoverItem{TMDBID: 37854, Type: domain.MediaTypeTV, Title: "航海王", EnTitle: "One Piece", Year: "1999", VoteCount: 4500, PosterPath: "/p.jpg"},
			kw:       "One Piece",
			wantYear: 2026, season: 1, episode: 1180, minTotal: 30,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc, ts := scoreDiscoverCandidateWithRawKeywords(tc.item, []string{tc.kw}, nil, tc.wantYear, domain.MediaTypeTV, tc.season, tc.episode)
			if ts < 20 || sc < tc.minTotal {
				t.Fatalf("期望精确命中且得分 >= %.1f，实际 sc=%.2f ts=%.2f", tc.minTotal, sc, ts)
			}
		})
	}
}
