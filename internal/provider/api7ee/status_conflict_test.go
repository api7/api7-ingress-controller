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

package api7ee

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv2 "github.com/apache/apisix-ingress-controller/api/v2"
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
// error recorded for them must not be cleared.
func TestSyncKeepsResourceFailuresOfASkippedGatewayProxy(t *testing.T) {
	const first, second, syncFailure = "GatewayProxy/default/first", "GatewayProxy/default/second", "unknown plugin"
	firstRoute := types.NamespacedNameKind{Namespace: "routes", Name: "first-route", Kind: types.KindApisixRoute}
	secondRoute := types.NamespacedNameKind{Namespace: "routes", Name: "second-route", Kind: types.KindApisixRoute}

	recorder := &routeStatusRecorder{accepted: map[string]bool{}}
	d := &api7eeProvider{
		log:     logr.Discard(),
		updater: recorder,
		statusUpdateMap: map[string]map[types.NamespacedNameKind][]string{
			first:  {firstRoute: {syncFailure}},
			second: {secondRoute: {syncFailure}},
		},
	}

	d.handleADCExecutionErrors(nil, map[string]common.TargetConflict{second: {Holder: "default/first"}})

	assert.Equal(t, map[string]bool{firstRoute.Name: true, secondRoute.Name: false}, recorder.accepted)
	assert.Equal(t, map[string]map[types.NamespacedNameKind][]string{
		second: {secondRoute: {syncFailure}},
	}, d.statusUpdateMap)
}
