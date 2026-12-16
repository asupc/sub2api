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
			wg.Go(func() { entries[i] = fetchWorkbuddyCatalogRealm(fetchCtx, entries[i].Realm, accounts) })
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
	entry.Models = workbuddy.FallbackModels(realm)
	return entry
}
