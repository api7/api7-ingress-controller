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
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/apache/apisix-ingress-controller/api/v1alpha1"
)

// Only names in the default cluster domain are known to be Services of this cluster.
const clusterDomainSuffix = ".cluster.local"

// GatewayProxyTargets returns the control plane targets a GatewayProxy writes to with
// adminKey. A full sync replaces everything the controller manages on a target, so two
// GatewayProxies sharing any target overwrite each other.
//
// Targets come from the declared Service and endpoints rather than resolved Pod
// addresses: Pod IPs are reused and churn during rollouts. An endpoint that is the
// cluster DNS name of a Service maps to the same target as a reference to that Service.
//
// An API7 gateway group admin key confines its writes to that gateway group, so its
// targets are scoped to the group, and GatewayProxies syncing different gateway groups of
// one control plane do not share a target.
func GatewayProxyTargets(gp *v1alpha1.GatewayProxy, adminKey string) []string {
	if gp == nil || gp.Spec.Provider == nil || gp.Spec.Provider.Type != v1alpha1.ProviderTypeControlPlane {
		return nil
	}
	cp := gp.Spec.Provider.ControlPlane
	if cp == nil {
		return nil
	}

	targets := make([]string, 0, len(cp.Endpoints)+1)
	if cp.Service != nil && cp.Service.Name != "" {
		targets = append(targets, serviceTarget(gp.Namespace, cp.Service.Name, strconv.Itoa(int(cp.Service.Port))))
	}
	for _, endpoint := range cp.Endpoints {
		targets = append(targets, endpointTarget(endpoint))
	}
	if group := gatewayGroupID(adminKey); group != "" {
		for i := range targets {
			targets[i] += " gateway group " + group
		}
	}
	slices.Sort(targets)
	return slices.Compact(targets)
}

// SharedGatewayProxyTargets returns the targets present in both sorted lists.
func SharedGatewayProxyTargets(a, b []string) []string {
	var shared []string
	for _, target := range a {
		if _, found := slices.BinarySearch(b, target); found {
			shared = append(shared, target)
		}
	}
	return shared
}

func serviceTarget(namespace, name, port string) string {
	return fmt.Sprintf("Service %s/%s:%s", namespace, name, port)
}

// endpointTarget keeps the path prefix, as requests to the Admin API are sent below it
// and a reverse proxy can route each prefix to a different control plane.
func endpointTarget(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "endpoint " + endpoint
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	if path == "" {
		if svc, ns, ok := strings.Cut(strings.TrimSuffix(host, clusterDomainSuffix), "."); ok {
			if ns, ok := strings.CutSuffix(ns, ".svc"); ok && !strings.Contains(ns, ".") {
				return serviceTarget(ns, svc, port)
			}
		}
	}
	return "endpoint " + net.JoinHostPort(host, port) + path
}

// gatewayGroupAdminKeyPrefix prefixes the admin key of an API7 gateway group. The API7
// control plane derives the gateway group from the key itself: the last dash-separated
// part is the gateway group ID, without the dashes of a UUID, and a key in the old
// two-part format ends with it.
const gatewayGroupAdminKeyPrefix = "a7adm-"

func gatewayGroupID(adminKey string) string {
	if !strings.HasPrefix(adminKey, gatewayGroupAdminKeyPrefix) {
		return ""
	}
	parts := strings.SplitN(adminKey, "-", 3)
	id := parts[len(parts)-1]
	if len(parts) == 2 {
		if len(id) < 32 {
			return ""
		}
		id = id[len(id)-32:]
	}
	if len(id) == 32 {
		return id[0:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:32]
	}
	return id
}
