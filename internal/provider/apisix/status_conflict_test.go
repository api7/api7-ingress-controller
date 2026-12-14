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
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	adctypes "github.com/apache/apisix-ingress-controller/api/adc"
	apiv2 "github.com/apache/apisix-ingress-controller/api/v2"
	adcclient "github.com/apache/apisix-ingress-controller/internal/adc/client"
	"github.com/apache/apisix-ingress-controller/internal/controller/status"
	"github.com/apache/apisix-ingress-controller/internal/provider/common"
	"github.com/apache/apisix-ingress-controller/internal/types"
)

type routeStatusRecorder struct {
	accepted map[string]bool
}

func (r *routeStatusRecorder) Update(u status.Update) {
	if _, ok := u.Resource.(*apiv2.ApisixRoute); !ok {
		return
	}
	route := u.Mutator.Mutate(&apiv2.ApisixRoute{}).(*apiv2.ApisixRoute)
	for _, c := range route.Status.Conditions {
		if c.Type == string(apiv2.ConditionTypeAccepted) {
			r.accepted[u.NamespacedName.Name] = c.Status == metav1.ConditionTrue
		}
	}
}

// The resources of a GatewayProxy skipped for a target conflict are not synced, so a sync
// error recorded for them must not be cleared, unless the resource has moved to another
// GatewayProxy since.
func TestSyncKeepsResourceFailuresOfASkippedGatewayProxy(t *testing.T) {
	const syncFailure = "unknown plugin"
	first := types.NamespacedNameKind{Namespace: "proxies", Name: "first", Kind: types.KindGatewayProxy}
	second := types.NamespacedNameKind{Namespace: "proxies", Name: "second", Kind: types.KindGatewayProxy}
	firstRoute := types.NamespacedNameKind{Namespace: "routes", Name: "first-route", Kind: types.KindApisixRoute}
	secondRoute := types.NamespacedNameKind{Namespace: "routes", Name: "second-route", Kind: types.KindApisixRoute}
	// movedRoute failed through the second GatewayProxy and was then moved to the first.
	movedRoute := types.NamespacedNameKind{Namespace: "routes", Name: "moved-route", Kind: types.KindApisixRoute}

	adc, err := adcclient.New(logr.Discard(), "apisix", time.Second)
	require.NoError(t, err)
	firstConfig := map[types.NamespacedNameKind]adctypes.Config{first: {Name: first.String()}}
	adc.ConfigManager.Update(firstRoute, firstConfig)
	adc.ConfigManager.Update(movedRoute, firstConfig)
	adc.ConfigManager.Update(secondRoute, map[types.NamespacedNameKind]adctypes.Config{second: {Name: second.String()}})

	recorder := &routeStatusRecorder{accepted: map[string]bool{}}
	d := &apisixProvider{
		client:  adc,
		log:     logr.Discard(),
		updater: recorder,
		statusUpdateMap: map[string]map[types.NamespacedNameKind][]string{
			first.String():  {firstRoute: {syncFailure}},
			second.String(): {secondRoute: {syncFailure}, movedRoute: {syncFailure}},
		},
	}

	d.handleADCExecutionErrors(nil, map[string]common.TargetConflict{second.String(): {Holder: "proxies/first"}})

	assert.Equal(t, map[string]bool{firstRoute.Name: true, secondRoute.Name: false, movedRoute.Name: true}, recorder.accepted)
	assert.Equal(t, map[string]map[types.NamespacedNameKind][]string{
		second.String(): {secondRoute: {syncFailure}},
	}, d.statusUpdateMap)
}
