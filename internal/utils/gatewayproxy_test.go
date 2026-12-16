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

package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/apache/apisix-ingress-controller/api/v1alpha1"
)

func newControlPlaneGatewayProxy(namespace string, service *v1alpha1.ProviderService, endpoints ...string) *v1alpha1.GatewayProxy {
	return &v1alpha1.GatewayProxy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "gp"},
		Spec: v1alpha1.GatewayProxySpec{
			Provider: &v1alpha1.GatewayProxyProvider{
				Type: v1alpha1.ProviderTypeControlPlane,
				ControlPlane: &v1alpha1.ControlPlaneProvider{
					Service:   service,
					Endpoints: endpoints,
				},
			},
		},
	}
}

func TestGatewayProxyTargets(t *testing.T) {
	cases := []struct {
		name string
		gp   *v1alpha1.GatewayProxy
		want []string
	}{
		{
			name: "nil",
		},
		{
			name: "no provider",
			gp:   &v1alpha1.GatewayProxy{},
		},
		{
			name: "service",
			gp:   newControlPlaneGatewayProxy("ns", &v1alpha1.ProviderService{Name: "apisix-admin", Port: 9180}),
			want: []string{"Service ns/apisix-admin:9180"},
		},
		{
			name: "endpoints are normalized",
			gp: newControlPlaneGatewayProxy("ns", nil,
				"http://10.0.0.1:9180",
				"https://10.0.0.1:9180",
				"http://Admin.Example.com",
				"https://admin.example.com",
			),
			want: []string{
				"endpoint 10.0.0.1:9180",
				"endpoint admin.example.com:443",
				"endpoint admin.example.com:80",
			},
		},
		{
			name: "service DNS endpoints map to the service",
			gp: newControlPlaneGatewayProxy("other", nil,
				"http://apisix-admin.ns.svc:9180",
				"http://apisix-admin.ns.svc.cluster.local:9180",
				"http://apisix-admin.ns.svc.cluster.local.:9180/",
			),
			want: []string{"Service ns/apisix-admin:9180"},
		},
		{
			name: "path prefixes are distinct targets",
			gp: newControlPlaneGatewayProxy("ns", nil,
				"https://admin.example.com",
				"https://admin.example.com/",
				"https://admin.example.com/prod",
				"https://admin.example.com/staging/",
			),
			want: []string{
				"endpoint admin.example.com:443",
				"endpoint admin.example.com:443/prod",
				"endpoint admin.example.com:443/staging",
			},
		},
		{
			name: "only service DNS names of this cluster map to a service",
			gp: newControlPlaneGatewayProxy("ns", nil,
				"http://apisix-admin.prod.svc.east.example:9180",
				"http://apisix-admin.prod.svc.west.example:9180",
				"http://apisix-admin.prod.svc:9180/prefix",
			),
			want: []string{
				"endpoint apisix-admin.prod.svc.east.example:9180",
				"endpoint apisix-admin.prod.svc.west.example:9180",
				"endpoint apisix-admin.prod.svc:9180/prefix",
			},
		},
		{
			name: "service and endpoints are combined",
			gp: newControlPlaneGatewayProxy("ns", &v1alpha1.ProviderService{Name: "apisix-admin", Port: 9180},
				"http://[::1]:9180",
			),
			want: []string{"Service ns/apisix-admin:9180", "endpoint [::1]:9180"},
		},
		{
			name: "unparsable endpoint is kept verbatim",
			gp:   newControlPlaneGatewayProxy("ns", nil, "10.0.0.1:9180"),
			want: []string{"endpoint 10.0.0.1:9180"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, GatewayProxyTargets(tc.gp, "admin-key"))
		})
	}
}

func TestSharedGatewayProxyTargets(t *testing.T) {
	a := GatewayProxyTargets(newControlPlaneGatewayProxy("ns", &v1alpha1.ProviderService{Name: "apisix-admin", Port: 9180},
		"http://10.0.0.1:9180"), "admin-key")
	b := GatewayProxyTargets(newControlPlaneGatewayProxy("other", nil,
		"http://apisix-admin.ns.svc.cluster.local:9180", "http://10.0.0.2:9180"), "another-admin-key")
	c := GatewayProxyTargets(newControlPlaneGatewayProxy("ns", &v1alpha1.ProviderService{Name: "apisix-admin", Port: 9280}), "admin-key")

	assert.Equal(t, []string{"Service ns/apisix-admin:9180"}, SharedGatewayProxyTargets(a, b))
	assert.Empty(t, SharedGatewayProxyTargets(a, c))
}

func TestGatewayProxyTargetsAreScopedToTheGatewayGroup(t *testing.T) {
	gp := newControlPlaneGatewayProxy("ns", &v1alpha1.ProviderService{Name: "api7-dp-manager", Port: 7900})

	cases := []struct {
		name     string
		adminKey string
		want     []string
	}{
		{
			name:     "gateway group with a UUID",
			adminKey: "a7adm-ab12CD34ef56GH78-0a9f3f6c4f6e4e0f9b9d2e6f7a8b9c0d",
			want:     []string{"Service ns/api7-dp-manager:7900 gateway group 0a9f3f6c-4f6e-4e0f-9b9d-2e6f7a8b9c0d"},
		},
		{
			name:     "default gateway group",
			adminKey: "a7adm-ab12CD34ef56GH78-default",
			want:     []string{"Service ns/api7-dp-manager:7900 gateway group default"},
		},
		{
			name:     "old key format",
			adminKey: "a7adm-ab12CD340a9f3f6c4f6e4e0f9b9d2e6f7a8b9c0d",
			want:     []string{"Service ns/api7-dp-manager:7900 gateway group 0a9f3f6c-4f6e-4e0f-9b9d-2e6f7a8b9c0d"},
		},
		{
			name:     "not a gateway group admin key",
			adminKey: "a7ee-ab12CD34ef56GH78-0a9f3f6c4f6e4e0f9b9d2e6f7a8b9c0d",
			want:     []string{"Service ns/api7-dp-manager:7900"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, GatewayProxyTargets(gp, tc.adminKey))
		})
	}

	regenerated := GatewayProxyTargets(gp, "a7adm-zz99YY88xx77WW66-0a9f3f6c4f6e4e0f9b9d2e6f7a8b9c0d")
	assert.Equal(t, GatewayProxyTargets(gp, cases[0].adminKey), regenerated,
		"a regenerated admin key keeps the gateway group")
}
