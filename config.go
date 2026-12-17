package main

import (
	"log"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type AppConfig struct {
	Host      string `yaml:"host"`
	Port      int    `yaml:"port"`
	AuthToken string `yaml:"auth_token"`
	Timezone  string `yaml:"timezone"`
	DataDir   string `yaml:"data_dir"`
}

type TGConfig struct {
	SessionFile  string            `yaml:"session_file"`
	SessionSeed  string            `yaml:"session_seed"`
	Proxy        string            `yaml:"proxy"`
	APIID        int               `yaml:"api_id"`
	APIHash      string            `yaml:"api_hash"`
	Channels     []int64           `yaml:"channels"`
	ChannelBots  map[string]string `yaml:"channel_bots"`
	PollInterval int               `yaml:"poll_interval"`
	HistoryLimit int               `yaml:"history_limit"`
	Listen       bool              `yaml:"listen"`
	StartFrom    string            `yaml:"start_from"`
}

type TMDBConfig struct {
	APIKey   string `yaml:"api_key"`
	Language string `yaml:"language"`
	Timeout  int    `yaml:"timeout"`
	Proxy    string `yaml:"proxy"`
}

type LibraryConfig struct {
	Root         string            `yaml:"root"`
	URL          string            `yaml:"url"`
	APIKey       string            `yaml:"api_key"`
	Timeout      int               `yaml:"timeout"`
	StrmMap      [][]string        `yaml:"strm_map"`
	HotDir       string            `yaml:"hot_dir"`
	ScanInterval int               `yaml:"scan_interval"`
	CategoryMap  map[string]string `yaml:"category_map"`
}

type FinishConfig struct {
	IncludeCategories    []string `yaml:"include_categories"`
	ExcludeCategories    []string `yaml:"exclude_categories"`
	ExcludeGenres        []string `yaml:"exclude_genres"`
	RequireKeyword       bool     `yaml:"require_keyword"`
	RequireTMDBEnded     bool     `yaml:"require_tmdb_ended"`
	AllowEpisodeComplete bool     `yaml:"allow_episode_complete"`
	TrustMessageState    bool     `yaml:"trust_message_state"`
	AlwaysReshare        bool     `yaml:"always_reshare"`
	RecheckHours         int      `yaml:"recheck_hours"`
}

type TransferConfig struct {
	Enabled           bool              `yaml:"enabled"`
	DryRun            bool              `yaml:"dry_run"`
	Mode              string            `yaml:"mode"`
	NanShareBase      string            `yaml:"nanshare_base"`
	NanSharePanConfig string            `yaml:"nanshare_pan_config"`
	NanShareUser      string            `yaml:"nanshare_user"`
	NanSharePass      string            `yaml:"nanshare_pass"`
	Strategy          string            `yaml:"strategy"`
	ShareFolderMap    map[string]string `yaml:"share_folder_map"`
	Timeout           int               `yaml:"timeout"`
	ShareCheckHours   int               `yaml:"share_check_hours"`
	ShareCheckMinutes int               `yaml:"share_check_minutes"`
}

type CleanupConfig struct {
	Enabled          bool     `yaml:"enabled"`
	DryRun           bool     `yaml:"dry_run"`
	AllowPrefix      string   `yaml:"allow_prefix"`
	MaxPerRun        int      `yaml:"max_per_run"`
	OnlyFinished     bool     `yaml:"only_finished"`
	RequireArchived  bool     `yaml:"require_archived"`
	Auto             bool     `yaml:"auto"`
	AutoDelayMinutes int      `yaml:"auto_delay_minutes"`
	WaitArchive      bool     `yaml:"wait_archive"`
	QuietMinutes     int      `yaml:"quiet_minutes"`
	PendingDirs      []string `yaml:"pending_dirs"`
	RequireComplete  bool     `yaml:"require_complete"`
	Backend          string   `yaml:"backend"`
	CD2PathPrefix    string   `yaml:"cd2_path_prefix"`
	StrmRoots        []string `yaml:"strm_roots"`
}

type NotifyConfig struct {
	Enabled  bool   `yaml:"enabled"`
	TGChat   string `yaml:"tg_chat"`
	OnFinish bool   `yaml:"on_finish"`
	OnError  bool   `yaml:"on_error"`
}

type Config struct {
	App      AppConfig      `yaml:"app"`
	TG       TGConfig       `yaml:"tg"`
	TMDB     TMDBConfig     `yaml:"tmdb"`
	Library  LibraryConfig  `yaml:"library"`
	Finish   FinishConfig   `yaml:"finish"`
	Transfer TransferConfig `yaml:"transfer"`
	Cleanup  CleanupConfig  `yaml:"cleanup"`
	Notify   NotifyConfig   `yaml:"notify"`
}

func defaultConfig() Config {
	return Config{
		App: AppConfig{Host: "0.0.0.0", Port: 8897, Timezone: "Asia/Shanghai", DataDir: "/data"},
		TG: TGConfig{
			SessionFile: "/data/tg.session", PollInterval: 600, HistoryLimit: 80, Listen: false,
			ChannelBots: map[string]string{},
		},
		TMDB: TMDBConfig{Language: "zh-CN", Timeout: 20},
		Library: LibraryConfig{
			Root:         "/CloudNAS/CloudDrive/115open/Emby",
			URL:          "http://192.168.3.36:8096",
			Timeout:      8,
			StrmMap:      [][]string{{"/movie_strm/share_strm", "/strm"}},
			HotDir:       "正在热更",
			ScanInterval: 3600,
			CategoryMap: map[string]string{
				"国产剧": "电视剧/国产剧", "欧美剧": "电视剧/欧美剧", "日韩剧": "电视剧/日韩剧",
				"港台剧": "电视剧/港台剧", "国漫": "动漫/国漫", "日漫": "动漫/日漫",
				"欧美漫": "动漫/欧美漫", "纪录片": "纪录片", "综艺": "综艺", "日番": "日番",
				"电影": "电影", "儿童": "少儿", "少儿": "少儿",
			},
		},
		Finish: FinishConfig{
			ExcludeGenres:        []string{"同性"},
			RequireKeyword:       true,
			RequireTMDBEnded:     true,
			AllowEpisodeComplete: true,
			TrustMessageState:    true,
			AlwaysReshare:        true,
			RecheckHours:         6,
		},
		Transfer: TransferConfig{
			DryRun: true, Mode: "nanshare", NanShareBase: "http://127.0.0.1:8115",
			NanSharePanConfig: "115", Strategy: "reshare", Timeout: 30,
			ShareCheckHours: 6, ShareCheckMinutes: 30,
			ShareFolderMap: map[string]string{},
		},
		Cleanup: CleanupConfig{
			DryRun: true, AllowPrefix: "/CloudNAS/CloudDrive/115open/Emby", MaxPerRun: 10,
			OnlyFinished: true, RequireArchived: true, Auto: true, AutoDelayMinutes: 120,
			WaitArchive: true, QuietMinutes: 20,
			PendingDirs: []string{
				"/CloudNAS/CloudDrive/115open/归档/自动推送",
				"/CloudNAS/CloudDrive/115open/归档/整理",
			},
			RequireComplete: true, Backend: "cd2", CD2PathPrefix: "/CloudNAS/CloudDrive",
			StrmRoots: []string{"/media"},
		},
		Notify: NotifyConfig{OnFinish: true, OnError: true},
	}
}

func loadConfig() Config {
	cfg := defaultConfig()
	path := os.Getenv("CONFIG_PATH")
	if path == "" {
		path = "/data/config.yaml"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		log.Printf("WARN settings | 配置文件不存在：%s，使用内置默认值", path)
	} else {
		raw = []byte(strings.ReplaceAll(string(raw), "\r", ""))
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			log.Printf("WARN settings | 解析配置失败 %s: %v", path, err)
		}
	}
	// 环境变量覆盖（敏感值只从 env 读）
	if v := strings.TrimSpace(os.Getenv("TG_API_ID")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.TG.APIID = n
		}
	}
	envStr(&cfg.TG.APIHash, "TG_API_HASH")
	envStr(&cfg.TG.Proxy, "TG_PROXY")
	envStr(&cfg.TG.SessionFile, "TG_SESSION")
	envStr(&cfg.TG.SessionSeed, "TG_SESSION_SEED")
	envStr(&cfg.TMDB.APIKey, "TMDB_API_KEY")
	envStr(&cfg.Transfer.NanShareUser, "NS_USER")
	envStr(&cfg.Transfer.NanSharePass, "NS_PASS")
	envStr(&cfg.Library.APIKey, "EMBY_KEY")
	envStr(&cfg.Library.URL, "EMBY_URL")
	if v := os.Getenv("PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.App.Port = n
		}
	}
	if cfg.TMDB.Proxy == "" {
		cfg.TMDB.Proxy = cfg.TG.Proxy
	}
	if cfg.Cleanup.Backend == "" {
		cfg.Cleanup.Backend = "fuse"
	}
	if cfg.Notify.TGChat == "" {
		cfg.Notify.TGChat = ""
	}
	if cfg.Library.HotDir == "" {
		cfg.Library.HotDir = "正在热更"
	}
	if cfg.TG.PollInterval <= 0 {
		cfg.TG.PollInterval = 180
	}
	if cfg.Library.ScanInterval <= 0 {
		cfg.Library.ScanInterval = 3600
	}
	_ = cfg.App.Timezone
	return cfg
}

func envStr(dst *string, key string) {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		*dst = strings.TrimSpace(v)
	}
}
