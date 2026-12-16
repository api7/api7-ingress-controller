// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	adctypes "github.com/apache/apisix-ingress-controller/api/adc"
	"github.com/apache/apisix-ingress-controller/internal/controller/label"
	"github.com/apache/apisix-ingress-controller/internal/types"
)

const sharedTarget = "Service default/api7-dp-manager:7900 gateway group default"

func newConflictTestClient(t *testing.T) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var pushed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ADCServerRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		pushed = append(pushed, req.Task.Opts.CacheKey)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(adctypes.SyncResult{Status: adctypes.StatusSuccess})
	}))
	t.Cleanup(server.Close)
	t.Setenv("ADC_SERVER_URL", server.URL)

	c, err := New(logr.Discard(), "api7ee", time.Second)
	require.NoError(t, err)
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		defer func() { pushed = nil }()
		return pushed
	}
}

func conflictTestConfig(name string, created time.Time) (types.NamespacedNameKind, adctypes.Config) {
	key := types.NamespacedNameKind{Kind: types.KindGatewayProxy, Namespace: "default", Name: name}
	return key, adctypes.Config{
		Name:        key.String(),
		ServerAddrs: []string{"https://api7-dp-manager:7900"},
		Targets:     []string{sharedTarget},
		CreatedAt:   created,
	}
}

// TestSyncSkipsGatewayProxyThatSharesATarget covers both push paths: a full sync and an
// incremental resource push only go to the earliest GatewayProxy of a shared target, so
// the other one can neither delete nor add anything there.
func TestSyncSkipsGatewayProxyThatSharesATarget(t *testing.T) {
	c, pushed := newConflictTestClient(t)

	now := time.Now()
	firstKey, first := conflictTestConfig("first", now)
	secondKey, second := conflictTestConfig("second", now.Add(time.Second))
	for i, entry := range []struct {
		key types.NamespacedNameKind
		cfg adctypes.Config
	}{{firstKey, first}, {secondKey, second}} {
		gateway := types.NamespacedNameKind{Kind: types.KindGateway, Namespace: "default", Name: entry.key.Name}
		require.NoError(t, c.UpdateConfig(context.Background(), Task{
			Key:     gateway,
			Configs: map[types.NamespacedNameKind]adctypes.Config{entry.key: entry.cfg},
		}), "config %d", i)
	}

	_, err := c.Sync(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{first.Name}, pushed())

	route := types.NamespacedNameKind{Kind: types.KindHTTPRoute, Namespace: "default", Name: "route"}
	require.NoError(t, c.Update(context.Background(), Task{
		Key:           route,
		Configs:       map[types.NamespacedNameKind]adctypes.Config{secondKey: second},
		ResourceTypes: []string{adctypes.TypeService},
		Resources:     &adctypes.Resources{},
	}))
	assert.Empty(t, pushed(), "a resource of the GatewayProxy that lost the target must not be pushed")

	c.ConfigManager.DeleteConfig(firstKey)
	_, conflicts := c.LastSyncTargetConflicts()
	assert.Contains(t, conflicts, second.Name, "status follows the last full sync, not later changes")

	_, err = c.Sync(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{second.Name}, pushed(), "the next GatewayProxy takes the target over")
	_, conflicts = c.LastSyncTargetConflicts()
	assert.Empty(t, conflicts)
}

// TestDeletedGatewayProxyKeepsItsResources covers a GatewayProxy deleted while an
// IngressClass still references it: the routes belong to the IngressClass, so they are kept
// for a GatewayProxy recreated with the same name, and a route deleted or moved to another
// GatewayProxy meanwhile is still removed from the deleted one.
func TestDeletedGatewayProxyKeepsItsResources(t *testing.T) {
	ctx := context.Background()
	deletedKey, deletedConfig := conflictTestConfig("recreated", time.Now())
	otherKey, otherConfig := conflictTestConfig("other", time.Now())
	route := types.NamespacedNameKind{Kind: types.KindHTTPRoute, Namespace: "default", Name: "route"}
	labels := map[string]string{label.LabelKind: route.Kind, label.LabelNamespace: route.Namespace, label.LabelName: route.Name}
	apply := func(c *Client, key types.NamespacedNameKind, cfg adctypes.Config) {
		service := adctypes.NewDefaultService()
		service.Name, service.ID, service.Labels = route.Name, route.Name, labels
		require.NoError(t, c.Update(ctx, Task{
			Key:           route,
			Configs:       map[types.NamespacedNameKind]adctypes.Config{key: cfg},
			Labels:        labels,
			ResourceTypes: []string{adctypes.TypeService},
			Resources:     &adctypes.Resources{Services: []*adctypes.Service{service}},
		}))
	}
	servicesOf := func(c *Client, cfg adctypes.Config) int {
		resources, err := c.GetResources(cfg.Name)
		require.NoError(t, err)
		return len(resources.Services)
	}

	for _, tc := range []struct {
		name                   string
		meanwhile              func(c *Client)
		wantDeleted, wantOther int
	}{
		{name: "the route is kept", meanwhile: func(*Client) {}, wantDeleted: 1},
		{
			name: "the route is deleted",
			meanwhile: func(c *Client) {
				require.NoError(t, c.Delete(ctx, Task{Key: route, Labels: labels, ResourceTypes: []string{adctypes.TypeService}}))
			},
		},
		{
			name:      "the route moves to another GatewayProxy",
			meanwhile: func(c *Client) { apply(c, otherKey, otherConfig) },
			wantOther: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newConflictTestClient(t)
			apply(c, deletedKey, deletedConfig)

			c.RemoveGatewayProxyConfig(deletedKey)
			tc.meanwhile(c)
			c.ConfigManager.UpdateConfig(deletedKey, deletedConfig)

			assert.Equal(t, tc.wantDeleted, servicesOf(c, deletedConfig))
			assert.Equal(t, tc.wantOther, servicesOf(c, otherConfig))
		})
	}
}

// TestPushOfAGoneConfigKeepsOffAHeldTarget covers deleting a referrer of a GatewayProxy
// skipped for a target conflict while the GatewayProxy itself is being deleted: its config
// is gone by the time it is pushed, and must still not push to the target another
// GatewayProxy holds.
func TestPushOfAGoneConfigKeepsOffAHeldTarget(t *testing.T) {
	c, pushed := newConflictTestClient(t)
	ctx := context.Background()

	now := time.Now()
	secondKey, second := conflictTestConfig("second", now.Add(time.Second))
	delta := StoreDelta{Deleted: map[types.NamespacedNameKind]adctypes.Config{secondKey: second}}
	require.NoError(t, c.applySync(ctx, Task{Name: "ingress-class"}, delta))
	assert.Equal(t, []string{second.Name}, pushed(), "a config that shares no target cleans up its target")

	firstKey, first := conflictTestConfig("first", now)
	require.NoError(t, c.UpdateConfig(ctx, Task{
		Key:     types.NamespacedNameKind{Kind: types.KindGateway, Namespace: "default", Name: "first"},
		Configs: map[types.NamespacedNameKind]adctypes.Config{firstKey: first},
	}))
	require.NoError(t, c.applySync(ctx, Task{Name: "ingress-class"}, delta))
	assert.Empty(t, pushed())
}

// TestSyncSkipsAGatewayProxyDeletedMeanwhile covers deleting a GatewayProxy while a full
// sync pushes another one: its resources are dropped with it, and pushing what is left to
// the target the sync took from its snapshot would wipe that target.
func TestSyncSkipsAGatewayProxyDeletedMeanwhile(t *testing.T) {
	ctx := context.Background()
	keys := map[string]types.NamespacedNameKind{}
	var c *Client
	var mu sync.Mutex
	var pushed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ADCServerRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		pushed = append(pushed, req.Task.Opts.CacheKey)
		first := len(pushed) == 1
		mu.Unlock()
		if first {
			// Delete the other GatewayProxy while this one is being pushed.
			for name, key := range keys {
				if name != req.Task.Opts.CacheKey {
					c.RemoveGatewayProxyConfig(key)
				}
			}
		}
		_ = json.NewEncoder(w).Encode(adctypes.SyncResult{Status: adctypes.StatusSuccess})
	}))
	t.Cleanup(server.Close)
	t.Setenv("ADC_SERVER_URL", server.URL)
	var err error
	c, err = New(logr.Discard(), "api7ee", time.Second)
	require.NoError(t, err)

	for _, name := range []string{"a", "b"} {
		key, cfg := conflictTestConfig(name, time.Now())
		cfg.Targets = []string{"Service default/" + name + ":7900"}
		keys[cfg.Name] = key
		route := types.NamespacedNameKind{Kind: types.KindHTTPRoute, Namespace: "default", Name: name}
		labels := map[string]string{label.LabelKind: route.Kind, label.LabelNamespace: route.Namespace, label.LabelName: route.Name}
		service := adctypes.NewDefaultService()
		service.Name, service.ID, service.Labels = name, name, labels
		require.NoError(t, c.UpdateConfig(ctx, Task{
			Key:     types.NamespacedNameKind{Kind: types.KindGateway, Namespace: "default", Name: name},
			Configs: map[types.NamespacedNameKind]adctypes.Config{key: cfg},
		}))
		require.NoError(t, c.Insert(cfg.Name, []string{adctypes.TypeService},
			&adctypes.Resources{Services: []*adctypes.Service{service}}, labels))
	}

	_, err = c.Sync(ctx)
	require.NoError(t, err)
	assert.Len(t, pushed, 1, "the GatewayProxy deleted during the sync must not be pushed")
}
