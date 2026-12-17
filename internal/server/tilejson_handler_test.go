// Copyright 2026 Michael Davis
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Michad/tilegroxy/internal/authentications"
	"github.com/Michad/tilegroxy/internal/caches"
	"github.com/Michad/tilegroxy/internal/entities"
	"github.com/Michad/tilegroxy/internal/layers"
	"github.com/Michad/tilegroxy/pkg"
	"github.com/Michad/tilegroxy/pkg/config"
	"github.com/Michad/tilegroxy/pkg/entities/authentication"
	"github.com/Michad/tilegroxy/pkg/entities/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildTileJSONTestServing(t *testing.T, cfg config.Config) *generation {
	t.Helper()

	var auth authentication.Authentication = authentications.Noop{}
	var c cache.Cache = caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(c), nil, nil, nil)
	require.NoError(t, err)

	return testServing(&cfg, auth, lg)
}

func staticLayerConfig(id string) config.LayerConfig {
	return config.LayerConfig{ID: id, Provider: map[string]interface{}{"name": "static", "color": "FFF"}}
}

func Test_TileJSONHandler_ReloadEntities_SwapsGenerationAndReleasesOld(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true

	oldGen := newGeneration(&cfg, &entities.Entities{})
	newGen := oldGen.succeededBy(&entities.Entities{})

	h := newTileJSONHandler(newGenerationHolder(oldGen), true)

	h.mu.RLock()
	before := h.current
	h.mu.RUnlock()
	assert.Same(t, oldGen, before)

	h.reload(newGen)

	h.mu.RLock()
	after := h.current
	h.mu.RUnlock()
	assert.Same(t, newGen, after)

	require.Eventually(t, oldGen.isClosed, 5*time.Second, 10*time.Millisecond,
		"reload must release the superseded generation")
	assert.False(t, newGen.isClosed(), "the serving generation must stay open")
}

func Test_TileJSONHandlers_Disabled_NoOp(t *testing.T) {
	cfg := config.DefaultConfig()

	th := setupTileJSONHandlers(&cfg, newGenerationHolder(newGeneration(&cfg, nil)))

	// Must not panic even though TileJSON is disabled and no handlers were built
	th.wrapWithTelemetry()

	mux := &http.ServeMux{}
	th.registerRoutes(mux)

	assert.Nil(t, th.index, "disabled TileJSON must not build a handler")
}

func Test_TileJSONHandlers_WrapWithTelemetry_PreservesRouting(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)
	th := setupTileJSONHandlers(&cfg, newGenerationHolder(ent))
	th.wrapWithTelemetry()

	mux := &http.ServeMux{}
	th.registerRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "http://example.com"+th.indexPath, nil).WithContext(pkg.BackgroundContext())
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Result().StatusCode) //nolint:bodyclose // httptest recorder body needs no closing
}

func Test_TileJSONHandler_Index_ListsEligibleLayers(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{
		staticLayerConfig("main"),
		{
			ID:       "pattern1",
			Pattern:  "my_{name}_{version}",
			Examples: []string{"my_foo_v1", "my_bar_v2"},
			Provider: map[string]interface{}{"name": "static", "color": "FFF"},
		},
		{
			ID:       "pattern2",
			Pattern:  "other_{name}",
			Provider: map[string]interface{}{"name": "static", "color": "FFF"},
		},
	}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), true)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/tilejson.json", nil).WithContext(pkg.BackgroundContext())
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	var entries []tileJSONIndexEntry
	require.NoError(t, json.NewDecoder(res.Body).Decode(&entries))

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}

	// pattern2 has no examples, so it's excluded entirely
	assert.ElementsMatch(t, []string{"main", "my_foo_v1", "my_bar_v2"}, names)
}

func Test_TileJSONHandler_Document_PlainLayer(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	minZoom := 2
	maxZoom := 18
	layerCfg := staticLayerConfig("main")
	layerCfg.MinZoom = &minZoom
	layerCfg.MaxZoom = &maxZoom
	layerCfg.Description = "desc"
	layerCfg.Attribution = "attr"
	cfg.Layers = []config.LayerConfig{layerCfg}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main.json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", "main.json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))

	assert.Equal(t, "main", doc.Name)
	assert.Equal(t, "3.0.0", doc.TileJSON)
	assert.Equal(t, 2, doc.MinZoom)
	assert.Equal(t, 18, doc.MaxZoom)
	assert.Equal(t, "desc", doc.Description)
	assert.Equal(t, "attr", doc.Attribution)
	require.Len(t, doc.Tiles, 1)
	assert.Equal(t, "http://example.com/tiles/main/{z}/{x}/{y}", doc.Tiles[0])
}

func Test_TileJSONHandler_Document_UnknownLayer_Returns401(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/doesnotexist.json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", "doesnotexist.json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
}

func serveTileJSONDocument(t *testing.T, cfg config.Config, name string) *http.Response {
	t.Helper()

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/"+name+".json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", name+".json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	return w.Result()
}

func Test_TileJSONHandler_Document_PatternLayerWithoutExamples(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{
		{ID: "id1", Pattern: "my_{name}", Provider: map[string]interface{}{"name": "static", "color": "FFF"}},
	}

	res := serveTileJSONDocument(t, cfg, "my_foo")
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))

	assert.Equal(t, "my_foo", doc.Name)
	require.Len(t, doc.Tiles, 1)
	assert.Equal(t, "http://example.com/tiles/my_foo/{z}/{x}/{y}", doc.Tiles[0])
}

func Test_TileJSONHandler_Document_PatternNameOutsideExamples(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{
		{ID: "id1", Pattern: "my_{name}", Examples: []string{"my_foo"}, Provider: map[string]interface{}{"name": "static", "color": "FFF"}},
	}

	res := serveTileJSONDocument(t, cfg, "my_bar")
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	assert.Equal(t, "my_bar", doc.Name)
}

func Test_TileJSONHandler_Document_PatternParamValidatorRejects(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{
		{ID: "id1", Pattern: "my_{name}", ParamValidator: map[string]string{"name": "^[a-z]+$"}, Provider: map[string]interface{}{"name": "static", "color": "FFF"}},
	}

	res := serveTileJSONDocument(t, cfg, "my_FOO1")
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
}

func Test_TileJSONHandler_LayerScope_RestrictsIndexAndDocument(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main"), staticLayerConfig("other")}

	ent := buildTileJSONTestServing(t, cfg)
	indexHandler := newTileJSONHandler(newGenerationHolder(ent), true)
	docHandler := newTileJSONHandler(newGenerationHolder(ent), false)

	ctx := pkg.BackgroundContext()
	limitLayers, _ := pkg.LimitLayersFromContext(ctx)
	*limitLayers = true
	allowedLayers, _ := pkg.AllowedLayersFromContext(ctx)
	*allowedLayers = []string{"main"}

	// Index only lists the allowed layer
	req1 := httptest.NewRequest(http.MethodGet, "http://example.com/tilejson.json", nil).WithContext(ctx)
	w1 := httptest.NewRecorder()
	indexHandler.ServeHTTP(w1, req1)
	res1 := w1.Result()
	defer func() { require.NoError(t, res1.Body.Close()) }()

	var entries []tileJSONIndexEntry
	require.NoError(t, json.NewDecoder(res1.Body).Decode(&entries))
	require.Len(t, entries, 1)
	assert.Equal(t, "main", entries[0].Name)

	// The disallowed layer's document returns 401
	req2 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/other.json", nil).WithContext(ctx)
	req2.SetPathValue("layerjson", "other.json")
	w2 := httptest.NewRecorder()
	docHandler.ServeHTTP(w2, req2)
	res2 := w2.Result()
	defer func() { require.NoError(t, res2.Body.Close()) }()
	assert.Equal(t, http.StatusUnauthorized, res2.StatusCode)

	// The allowed layer's document succeeds
	req3 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main.json", nil).WithContext(ctx)
	req3.SetPathValue("layerjson", "main.json")
	w3 := httptest.NewRecorder()
	docHandler.ServeHTTP(w3, req3)
	res3 := w3.Result()
	defer func() { require.NoError(t, res3.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res3.StatusCode)
}

func Test_TileJSONHandler_LayerScope_IDsAndNames(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{
		{ID: "decoy", Pattern: "main", Examples: []string{"main"}, Provider: map[string]interface{}{"name": "static", "color": "FFF"}},
		{ID: "main", Pattern: "main_{a}", Examples: []string{"main_a", "main_b"}, Provider: map[string]interface{}{"name": "static", "color": "FFF"}},
	}

	ent := buildTileJSONTestServing(t, cfg)
	indexHandler := newTileJSONHandler(newGenerationHolder(ent), true)

	listed := func(ids, names []string) []string {
		ctx := pkg.BackgroundContext()
		limitLayers, _ := pkg.LimitLayersFromContext(ctx)
		*limitLayers = true
		allowedLayers, _ := pkg.AllowedLayersFromContext(ctx)
		*allowedLayers = ids
		allowedNames, _ := pkg.AllowedLayerNamesFromContext(ctx)
		*allowedNames = names

		req := httptest.NewRequest(http.MethodGet, "http://example.com/tilejson.json", nil).WithContext(ctx)
		w := httptest.NewRecorder()
		indexHandler.ServeHTTP(w, req)
		res := w.Result()
		defer func() { require.NoError(t, res.Body.Close()) }()

		var entries []tileJSONIndexEntry
		require.NoError(t, json.NewDecoder(res.Body).Decode(&entries))
		result := make([]string, 0, len(entries))
		for _, e := range entries {
			result = append(result, e.Name)
		}
		return result
	}

	assert.Equal(t, []string{"main_a", "main_b"}, listed([]string{"main"}, nil))
	assert.Equal(t, []string{"main"}, listed(nil, []string{"main"}))
	assert.Equal(t, []string{"main_b"}, listed(nil, []string{"main_b"}))
}

func Test_TileJSONHandler_AllowedArea_IntersectsBounds(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	layerCfg := staticLayerConfig("main")
	layerCfg.Bounds = config.BoundsConfig{South: -10, North: 10, West: -10, East: 10}
	layerCfg.DataType = config.DataTypeRaster
	cfg.Layers = []config.LayerConfig{layerCfg}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	ctx := pkg.BackgroundContext()
	ctxAllowedArea, _ := pkg.AllowedAreaFromContext(ctx)
	*ctxAllowedArea = pkg.Bounds{South: -5, North: 5, West: -5, East: 20, SRID: pkg.SRIDWGS84}

	req := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main.json", nil).WithContext(ctx)
	req.SetPathValue("layerjson", "main.json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	assert.Equal(t, []float64{-5, -5, 10, 5}, doc.Bounds)
}

func Test_TileJSONHandler_BaseURLs_Override(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Server.TileJSON.BaseURLs = []string{"https://tiles.example.com/maps"}
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	req := httptest.NewRequest(http.MethodGet, "http://internal-host/tiles/main.json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", "main.json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	require.Len(t, doc.Tiles, 1)
	assert.Equal(t, "https://tiles.example.com/maps/tiles/main/{z}/{x}/{y}", doc.Tiles[0])
	assert.Empty(t, res.Header.Values("Vary"), "the URLs don't depend on the request")
}

func Test_TileJSONHandler_BaseURLs_Multiple(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Server.TileJSON.BaseURLs = []string{"https://tiles-a.example.com", "https://tiles-b.example.com/maps"}
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	req := httptest.NewRequest(http.MethodGet, "http://internal-host/tiles/main.json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", "main.json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	require.Len(t, doc.Tiles, 2)
	assert.Equal(t, "https://tiles-a.example.com/tiles/main/{z}/{x}/{y}", doc.Tiles[0])
	assert.Equal(t, "https://tiles-b.example.com/maps/tiles/main/{z}/{x}/{y}", doc.Tiles[1])
}

// httptest requests come from 192.0.2.1
func forwardedTileJSON(t *testing.T, trusted []string, headers map[string]string) string {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Server.Forwarded.Trusted = trusted
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)
	prefixes, err := parseTrustedProxies(cfg.Server.Forwarded, cfg.Error.Messages)
	require.NoError(t, err)

	h := forwardedHandler{newTileJSONHandler(newGenerationHolder(ent), false), prefixes, cfg.Server.Forwarded.Headers, cfg.Server.Forwarded.Depth}

	req := httptest.NewRequest(http.MethodGet, "http://internal-host/tiles/main.json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", "main.json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	require.Len(t, doc.Tiles, 1)

	return doc.Tiles[0]
}

func Test_TileJSONHandler_ForwardedHeaders(t *testing.T) {
	tile := forwardedTileJSON(t, []string{"192.0.2.0/24"}, map[string]string{
		"X-Forwarded-Proto":  "https",
		"X-Forwarded-Host":   "public.example.com",
		"X-Forwarded-Prefix": "/maps",
	})

	assert.Equal(t, "https://public.example.com/maps/tiles/main/{z}/{x}/{y}", tile)
}

func Test_TileJSONHandler_ForwardedClientValueIgnored(t *testing.T) {
	tile := forwardedTileJSON(t, []string{"192.0.2.1"}, map[string]string{
		"X-Forwarded-Proto": "http, https",
		"X-Forwarded-Host":  "evil.example.com, public.example.com",
	})

	assert.Equal(t, "https://public.example.com/tiles/main/{z}/{x}/{y}", tile)
}

func Test_TileJSONHandler_VaryOnForwardedHeaders(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Server.Forwarded.Headers.Port = ""
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)

	for _, index := range []bool{false, true} {
		h := newTileJSONHandler(newGenerationHolder(ent), index)

		req := httptest.NewRequest(http.MethodGet, "http://internal-host/tiles/main.json", nil).WithContext(pkg.BackgroundContext())
		req.SetPathValue("layerjson", "main.json")
		w := httptest.NewRecorder()

		h.ServeHTTP(w, req)

		assert.Equal(t, []string{"X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Prefix"}, w.Result().Header.Values("Vary"))
	}
}

func Test_TileJSONHandler_ForwardedPort(t *testing.T) {
	tile := forwardedTileJSON(t, []string{"192.0.2.1"}, map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-Host":  "public.example.com",
		"X-Forwarded-Port":  "8443",
	})
	assert.Equal(t, "https://public.example.com:8443/tiles/main/{z}/{x}/{y}", tile)

	tile = forwardedTileJSON(t, []string{"192.0.2.1"}, map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-Host":  "public.example.com",
		"X-Forwarded-Port":  "443",
	})
	assert.Equal(t, "https://public.example.com/tiles/main/{z}/{x}/{y}", tile)

	tile = forwardedTileJSON(t, []string{"192.0.2.1"}, map[string]string{
		"X-Forwarded-Host": "public.example.com:9000",
		"X-Forwarded-Port": "8443",
	})
	assert.Equal(t, "http://public.example.com:9000/tiles/main/{z}/{x}/{y}", tile)
}

func Test_TileJSONHandler_ForwardedHeadersIgnoredFromUntrusted(t *testing.T) {
	headers := map[string]string{
		"X-Forwarded-Proto":  "https",
		"X-Forwarded-Host":   "public.example.com",
		"X-Forwarded-Prefix": "/maps",
	}

	assert.Equal(t, "http://internal-host/tiles/main/{z}/{x}/{y}", forwardedTileJSON(t, nil, headers))
	assert.Equal(t, "http://internal-host/tiles/main/{z}/{x}/{y}", forwardedTileJSON(t, []string{"10.0.0.0/8"}, headers))
}

func Test_TileJSONHandler_ForwardedInvalidValuesIgnored(t *testing.T) {
	tile := forwardedTileJSON(t, []string{"192.0.2.1"}, map[string]string{
		"X-Forwarded-Proto": "gopher",
		"X-Forwarded-Host":  "evil.example.com/path",
	})

	assert.Equal(t, "http://internal-host/tiles/main/{z}/{x}/{y}", tile)
}

// Discards the reload and shutdown plumbing these tests don't exercise
func setupTestRootHandler(cfg *config.Config, ent *entities.Entities) (http.Handler, error) {
	routes, err := setupHandlers(cfg, ent)

	return routes.root, err
}

func Test_SetupHandlers_TileJSON_RoutesRegistered(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	var auth authentication.Authentication = authentications.Noop{}
	var c cache.Cache = caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(c), nil, nil, nil)
	require.NoError(t, err)

	ent := &entities.Entities{LayerGroup: lg, Auth: auth}

	rootHandler, err := setupTestRootHandler(&cfg, ent)
	require.NoError(t, err)

	ts := httptest.NewServer(rootHandler)
	defer ts.Close()

	resIndex, err := http.Get(ts.URL + "/tilejson.json")
	require.NoError(t, err)
	defer func() { require.NoError(t, resIndex.Body.Close()) }()
	assert.Equal(t, http.StatusOK, resIndex.StatusCode)

	var indexEntries []tileJSONIndexEntry
	require.NoError(t, json.NewDecoder(resIndex.Body).Decode(&indexEntries))
	require.Len(t, indexEntries, 1)
	assert.Equal(t, "main", indexEntries[0].Name)

	resDoc, err := http.Get(ts.URL + "/tiles/main.json")
	require.NoError(t, err)
	defer func() { require.NoError(t, resDoc.Body.Close()) }()
	assert.Equal(t, http.StatusOK, resDoc.StatusCode)

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(resDoc.Body).Decode(&doc))
	assert.Equal(t, "main", doc.Name)
}

func Test_SetupHandlers_TileJSON_Disabled_RoutesNotRegistered(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	var auth authentication.Authentication = authentications.Noop{}
	var c cache.Cache = caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(c), nil, nil, nil)
	require.NoError(t, err)

	ent := &entities.Entities{LayerGroup: lg, Auth: auth}

	rootHandler, err := setupTestRootHandler(&cfg, ent)
	require.NoError(t, err)

	ts := httptest.NewServer(rootHandler)
	defer ts.Close()

	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(ts.URL + "/tilejson.json")
	require.NoError(t, err)
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.NotEqual(t, http.StatusOK, res.StatusCode, "TileJSON index should not be served when disabled")
}

// Regression test for #920: the tile route is registered at startup, so a reloaded tilepath would advertise URLs that 404
func Test_TileJSONHandler_Document_IgnoresReloadedServerConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.TileJSON.Enabled = true
	cfg.Layers = []config.LayerConfig{staticLayerConfig("main")}

	ent := buildTileJSONTestServing(t, cfg)
	h := newTileJSONHandler(newGenerationHolder(ent), false)

	h.reload(ent.succeededBy(&entities.Entities{LayerGroup: ent.layerGroup(), Auth: ent.auth()}))

	req := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main.json", nil).WithContext(pkg.BackgroundContext())
	req.SetPathValue("layerjson", "main.json")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	res := w.Result()
	defer func() { require.NoError(t, res.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res.StatusCode)

	var doc layers.TileJSONDocument
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	require.Len(t, doc.Tiles, 1)
	assert.Equal(t, "http://example.com/tiles/main/{z}/{x}/{y}", doc.Tiles[0])
}
