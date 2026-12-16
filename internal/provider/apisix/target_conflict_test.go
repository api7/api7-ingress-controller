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

package apisix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	adctypes "github.com/apache/apisix-ingress-controller/api/adc"
	"github.com/apache/apisix-ingress-controller/api/v1alpha1"
	adcclient "github.com/apache/apisix-ingress-controller/internal/adc/client"
	"github.com/apache/apisix-ingress-controller/internal/adc/translator"
	"github.com/apache/apisix-ingress-controller/internal/provider"
	"github.com/apache/apisix-ingress-controller/internal/types"
)

// TestTargetHandoverTriggersAFullSync covers the takeover of a shared target: the
// GatewayProxy that was skipped never had its resources pushed, so removing the holder
// or its referrer must trigger a full sync.
func TestTargetHandoverTriggersAFullSync(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(adctypes.SyncResult{Status: adctypes.StatusSuccess})
	}))
	defer server.Close()
	t.Setenv("ADC_SERVER_URL", server.URL)

	ctx := context.Background()
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ingressClass := func(name string) *networkingv1.IngressClass {
		return &networkingv1.IngressClass{
			TypeMeta:   metav1.TypeMeta{Kind: types.KindIngressClass, APIVersion: networkingv1.SchemeGroupVersion.String()},
			ObjectMeta: metav1.ObjectMeta{Name: name},
		}
	}
	addConfig := func(d *apisixProvider, name string, createdAfter time.Duration) {
		gatewayProxy := types.NamespacedNameKind{Kind: types.KindGatewayProxy, Namespace: "default", Name: name}
		d.client.ConfigManager.Update(types.NamespacedNameKind{Kind: types.KindIngressClass, Name: name},
			map[types.NamespacedNameKind]adctypes.Config{gatewayProxy: {
				Name:        gatewayProxy.String(),
				ServerAddrs: []string{"http://apisix-admin:9180"},
				Targets:     []string{"Service default/apisix-admin:9180"},
				CreatedAt:   epoch.Add(createdAfter),
			}})
	}
	newProvider := func(t *testing.T, shared bool) *apisixProvider {
		adc, err := adcclient.New(logr.Discard(), "apisix", time.Second)
		require.NoError(t, err)
		d := &apisixProvider{
			client:     adc,
			translator: translator.NewTranslator(logr.Discard(), ""),
			syncCh:     make(chan struct{}, 1),
			log:        logr.Discard(),
		}
		addConfig(d, "first", 0)
		if shared {
			addConfig(d, "second", time.Second)
		}
		return d
	}

	holder := &v1alpha1.GatewayProxy{
		TypeMeta:   metav1.TypeMeta{Kind: types.KindGatewayProxy, APIVersion: v1alpha1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "first"},
	}
	for _, tc := range []struct {
		name   string
		remove func(d *apisixProvider) error
	}{
		{
			name:   "the holder's IngressClass is deleted",
			remove: func(d *apisixProvider) error { return d.Delete(ctx, ingressClass("first")) },
		},
		{
			name:   "the holder is deleted",
			remove: func(d *apisixProvider) error { return d.Delete(ctx, holder) },
		},
		{
			name: "the holder no longer has a control plane",
			remove: func(d *apisixProvider) error {
				return d.Update(ctx, provider.NewDefaultTranslateContext(ctx), holder)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newProvider(t, false)
			require.NoError(t, tc.remove(d))
			assert.Empty(t, d.syncCh, "nothing is handed over without a shared target")

			d = newProvider(t, true)
			require.NoError(t, tc.remove(d))
			assert.Len(t, d.syncCh, 1, "the GatewayProxy that takes the target over must be pushed by a full sync")
		})
	}
}
