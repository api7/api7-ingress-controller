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

package common

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	adctypes "github.com/apache/apisix-ingress-controller/api/adc"
	"github.com/apache/apisix-ingress-controller/api/v1alpha1"
	"github.com/apache/apisix-ingress-controller/internal/controller/status"
	"github.com/apache/apisix-ingress-controller/internal/types"
)

var conflictTestEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func gatewayProxyKey(name string) types.NamespacedNameKind {
	return types.NamespacedNameKind{Namespace: "default", Name: name, Kind: types.KindGatewayProxy}
}

func conflictTestConfig(name string, createdAfter time.Duration, targets ...string) adctypes.Config {
	return adctypes.Config{
		Name:      gatewayProxyKey(name).String(),
		Targets:   targets,
		CreatedAt: conflictTestEpoch.Add(createdAfter),
	}
}

func TestResolveTargetConflicts(t *testing.T) {
	cases := []struct {
		name    string
		configs []adctypes.Config
		unused  []string
		want    map[string]TargetConflict
	}{
		{
			name: "distinct targets do not conflict",
			configs: []adctypes.Config{
				conflictTestConfig("a", 0, "Service default/dp-manager:7900 gateway group a"),
				conflictTestConfig("b", time.Second, "Service default/dp-manager:7900 gateway group b"),
			},
			want: map[string]TargetConflict{},
		},
		{
			name: "the earliest created GatewayProxy wins",
			configs: []adctypes.Config{
				conflictTestConfig("a", time.Second, "Service default/x:9180"),
				conflictTestConfig("b", 0, "Service default/x:9180", "endpoint 10.0.0.1:9180"),
			},
			want: map[string]TargetConflict{
				"a": {Holder: "default/b", Targets: []string{"Service default/x:9180"}},
			},
		},
		{
			name: "the name breaks a creation time tie",
			configs: []adctypes.Config{
				conflictTestConfig("b", 0, "Service default/x:9180"),
				conflictTestConfig("a", 0, "Service default/x:9180"),
			},
			want: map[string]TargetConflict{
				"b": {Holder: "default/a", Targets: []string{"Service default/x:9180"}},
			},
		},
		{
			name: "a referenced GatewayProxy wins over an older unreferenced one",
			configs: []adctypes.Config{
				conflictTestConfig("old", 0, "Service default/x:9180"),
				conflictTestConfig("new", time.Second, "Service default/x:9180"),
			},
			unused: []string{"old"},
			want: map[string]TargetConflict{
				"old": {Holder: "default/new", Targets: []string{"Service default/x:9180"}},
			},
		},
		{
			name: "a GatewayProxy that is not synced does not block others",
			configs: []adctypes.Config{
				conflictTestConfig("a", 0, "Service default/x:9180"),
				conflictTestConfig("b", time.Second, "Service default/x:9180", "Service default/y:9180"),
				conflictTestConfig("c", 2*time.Second, "Service default/y:9180"),
			},
			want: map[string]TargetConflict{
				"b": {Holder: "default/a", Targets: []string{"Service default/x:9180"}},
			},
		},
		{
			name: "a config without targets never conflicts",
			configs: []adctypes.Config{
				conflictTestConfig("a", 0),
				conflictTestConfig("b", time.Second),
			},
			want: map[string]TargetConflict{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configs := map[types.NamespacedNameKind]adctypes.Config{}
			for _, cfg := range tc.configs {
				var key types.NamespacedNameKind
				assert.NoError(t, key.FromString(cfg.Name))
				configs[key] = cfg
			}
			unused := map[types.NamespacedNameKind]bool{}
			for _, name := range tc.unused {
				unused[gatewayProxyKey(name)] = true
			}

			got := ResolveTargetConflicts(configs, func(key types.NamespacedNameKind) bool { return !unused[key] })

			want := map[string]TargetConflict{}
			for name, conflict := range tc.want {
				want[gatewayProxyKey(name).String()] = conflict
			}
			assert.Equal(t, want, got)
		})
	}
}

type recordingUpdater struct {
	updates []status.Update
}

func (u *recordingUpdater) Update(update status.Update) {
	u.updates = append(u.updates, update)
}

func TestReportTargetConflicts(t *testing.T) {
	conflicted := conflictTestConfig("conflicted", time.Second, "Service default/x:9180")
	resolved := conflictTestConfig("resolved", 0, "Service default/x:9180")
	configs := map[types.NamespacedNameKind]adctypes.Config{
		gatewayProxyKey("conflicted"): conflicted,
		gatewayProxyKey("resolved"):   resolved,
	}
	conflicts := map[string]TargetConflict{
		conflicted.Name: {Holder: "default/resolved", Targets: []string{"Service default/x:9180"}},
	}

	updater := &recordingUpdater{}
	ReportTargetConflicts(updater, configs, conflicts)
	assert.Len(t, updater.updates, 2)

	previouslyConflicted := &v1alpha1.GatewayProxy{Status: v1alpha1.GatewayProxyStatus{Conditions: []metav1.Condition{{
		Type:   GatewayProxyConditionDataPlaneAvailable,
		Status: metav1.ConditionFalse,
		Reason: GatewayProxyReasonTargetConflict,
	}}}}
	for _, update := range updater.updates {
		got := update.Mutator.Mutate(previouslyConflicted).(*v1alpha1.GatewayProxy)
		cond := meta.FindStatusCondition(got.Status.Conditions, GatewayProxyConditionDataPlaneAvailable)
		switch update.NamespacedName {
		case gatewayProxyKey("conflicted").NamespacedName():
			if assert.NotNil(t, cond) {
				assert.Equal(t, metav1.ConditionFalse, cond.Status)
				assert.Equal(t, GatewayProxyReasonTargetConflict, cond.Reason)
				assert.Contains(t, cond.Message, "[Service default/x:9180] already synced by GatewayProxy default/resolved")
			}
		case gatewayProxyKey("resolved").NamespacedName():
			assert.Nil(t, cond, "a GatewayProxy synced again must not keep the conflict")
		default:
			t.Errorf("unexpected update for %s", update.NamespacedName)
		}
	}
}
