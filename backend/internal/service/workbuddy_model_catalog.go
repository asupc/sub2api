package service

import (
	"context"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/workbuddy"
	"golang.org/x/sync/singleflight"
)

// WorkbuddyModelCatalog groups capabilities by upstream realm, not by downstream model alias.
type WorkbuddyModelCatalog struct {
	Status string                `json:"status"`
	Realm  string                `json:"realm"`
	Models []workbuddy.ModelInfo `json:"models"`
}

type workbuddyModelCatalogCache struct {
	mu      sync.Mutex
	entries []WorkbuddyModelCatalog
	expires time.Time
	flight  singleflight.Group
}

func (c *workbuddyModelCatalogCache) get() []WorkbuddyModelCatalog {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expires) {
		return c.entries
	}
	return nil
}

// lastEntries 返回最近一次写入的目录条目（无论 TTL 是否过期，供 B3 失败时保留旧 live 快照）。
func (c *workbuddyModelCatalogCache) lastEntries() []WorkbuddyModelCatalog {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries
}

func (s *WorkbuddyOAuthService) GetModelCatalog(ctx context.Context, refresh bool) ([]WorkbuddyModelCatalog, error) {
	cache := &s.modelCatalog
	if !refresh {
		if entries := cache.get(); entries != nil {
			return entries, nil
		}
	}
	result := cache.flight.DoChan("catalog", func() (any, error) {
		if !refresh {
			if entries := cache.get(); entries != nil {
				return entries, nil
			}
		}
		// B3：先取上一次缓存，作为本轮刷新失败时可沿用的上次 live 快照来源。
		prevLive := map[string][]workbuddy.ModelInfo{}
		for _, pe := range cache.lastEntries() {
			if pe.Status == "live" && len(pe.Models) > 0 {
				prevLive[pe.Realm] = pe.Models
			}
		}
		// Bound the shared refresh independently of any one browser's request lifetime.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 18*time.Second)
		defer cancel()
		accounts, err := s.accountRepo.ListByPlatform(fetchCtx, PlatformWorkbuddy)
		if err != nil {
			return nil, err
		}
		entries := []WorkbuddyModelCatalog{{Realm: workbuddy.RealmCN}, {Realm: workbuddy.RealmGlobal}}
		var wg sync.WaitGroup
		for i := range entries {
			wg.Go(func() {
				entries[i] = fetchWorkbuddyCatalogRealmWithPrev(fetchCtx, entries[i].Realm, accounts, prevLive[entries[i].Realm])
			})
		}
		wg.Wait()
		ttl := 5 * time.Minute
		for _, entry := range entries {
			if entry.Status != "live" {
				ttl = 30 * time.Second
			}
		}
		cache.mu.Lock()
		cache.entries, cache.expires = entries, time.Now().Add(ttl)
		cache.mu.Unlock()
		return entries, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-result:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]WorkbuddyModelCatalog), nil
	}
}

func fetchWorkbuddyCatalogRealm(ctx context.Context, realm string, accounts []Account) WorkbuddyModelCatalog {
	return fetchWorkbuddyCatalogRealmWithPrev(ctx, realm, accounts, nil)
}

// fetchWorkbuddyCatalogRealmWithPrev 探测 realm 目录；全部失败时优先保留 prevModels
// （上一次 Status=="live" 的真实目录副本），无上次 live 缓存才回退静态 FallbackModels。
// 注：Status 保持 "unavailable" 而非新造 "stale" —— 前端 CreditModelsTab.vue 的
// sourceLabels 只识别 live / no_account / unavailable 三个枚举，避免前端标签显示空白；
// Status 非 live 也使 GetModelCatalog 继续采用 30s 短 TTL 快重试。
func fetchWorkbuddyCatalogRealmWithPrev(ctx context.Context, realm string, accounts []Account, prevModels []workbuddy.ModelInfo) WorkbuddyModelCatalog {
	entry := WorkbuddyModelCatalog{Realm: realm, Status: "no_account"}
	for i := range accounts {
		if ctx.Err() != nil {
			break
		}
		account := &accounts[i]
		if account.Status != StatusActive || workbuddy.ResolveRealm(account.GetCredential("realm"), account.GetCredential("domain")) != realm {
			continue
		}
		entry.Status = "unavailable"
		cred, err := parseWorkbuddyCredentials(account)
		if err != nil || cred.RealmNormalized() != realm {
			continue
		}
		client := workbuddy.NewClient(newWorkbuddyHTTPClient(upstreamModelsProxyURL(account), 6*time.Second))
		models, err := client.FetchModels(ctx, cred)
		if err == nil && len(models) != 0 {
			entry.Status, entry.Models = "live", models
			return entry
		}
	}
	if entry.Status == "unavailable" && len(prevModels) > 0 {
		entry.Models = append([]workbuddy.ModelInfo(nil), prevModels...)
		return entry
	}
	entry.Models = workbuddy.FallbackModels(realm)
	return entry
}
