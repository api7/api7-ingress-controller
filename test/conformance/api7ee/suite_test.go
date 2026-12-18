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
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/gruntwork-io/terratest/modules/k8s"
	"github.com/gruntwork-io/terratest/modules/retry"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/apache/apisix-ingress-controller/test/conformance/dataplane"
	"github.com/apache/apisix-ingress-controller/test/e2e/framework"
)

var gatewayClassName = "apisix"
var controllerName = "apisix.apache.org/apisix-ingress-controller"

var gatewayClass = fmt.Sprintf(`
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: %s
spec:
  controllerName: %s
`, gatewayClassName, controllerName)

func deleteNamespace(kubectl *k8s.KubectlOptions) {
	// gateway api conformance test namespaces
	namespacesToDelete := []string{
		"gateway-conformance-infra",
		"gateway-conformance-web-backend",
		"gateway-conformance-app-backend",
		"apisix-conformance-test",
	}

	for _, ns := range namespacesToDelete {
		_, err := k8s.GetNamespaceE(GinkgoT(), kubectl, ns)
		if err == nil {
			// Namespace exists, delete it
			GinkgoT().Logf("Deleting existing namespace: %s", ns)
			err := k8s.DeleteNamespaceE(GinkgoT(), kubectl, ns)
			if err != nil {
				GinkgoT().Logf("Error deleting namespace %s: %v", ns, err)
				continue
			}

			// Wait for deletion to complete by checking until GetNamespaceE returns an error
			_, err = retry.DoWithRetryE(
				GinkgoT(),
				fmt.Sprintf("Waiting for namespace %s to be deleted", ns),
				30,
				5*time.Second,
				func() (string, error) {
					_, err := k8s.GetNamespaceE(GinkgoT(), kubectl, ns)
					if err != nil {
						// Namespace is gone, which is what we want
						return "Namespace deleted", nil
					}
					return "", fmt.Errorf("namespace %s still exists", ns)
				},
			)

			if err != nil {
				GinkgoT().Logf("Error waiting for namespace %s to be deleted: %v", ns, err)
			}
		} else {
			GinkgoT().Logf("Namespace %s does not exist or cannot be accessed", ns)
		}
	}
}

func TestMain(m *testing.M) {
	RegisterFailHandler(Fail)
	f := framework.NewFramework()

	f.BeforeSuite()

	// Check and delete specific namespaces if they exist
	kubectl := k8s.NewKubectlOptions("", "", "default")
	deleteNamespace(kubectl)
	dataplane.DeleteAll(true)

	namespace := "apisix-conformance-test"

	k8s.KubectlApplyFromString(GinkgoT(), kubectl, gatewayClass)
	defer k8s.KubectlDeleteFromString(GinkgoT(), kubectl, gatewayClass)
	k8s.CreateNamespace(GinkgoT(), kubectl, namespace)
	defer k8s.DeleteNamespace(GinkgoT(), kubectl, namespace)

	f.DeployIngress(framework.IngressDeployOpts{
		ControllerName: "apisix.apache.org/apisix-ingress-controller",
		Namespace:      namespace,
		InitSyncDelay:  1 * time.Minute,
		ProviderType:   "api7ee",
	})

	code := m.Run()

	dataplane.DeleteAll(false)

	f.AfterSuite()

	os.Exit(code)
}

// deployGateway isolates the Gateway on the control plane as well: the data plane
// only serves the gateway group created for it.
func deployGateway(namespace string, ports dataplane.Ports) (*dataplane.Dataplane, error) {
	f := framework.GetFramework()
	gatewayGroupID, err := f.CreateNewGatewayGroupWithIngressE()
	if err != nil {
		return nil, err
	}

	svc := f.DeployGateway(&framework.API7DeployOptions{
		Namespace:              namespace,
		GatewayGroupID:         gatewayGroupID,
		DPManagerEndpoint:      framework.DPManagerTLSEndpoint,
		SetEnv:                 true,
		SSLKey:                 framework.TestKey,
		SSLCert:                framework.TestCert,
		TLSEnabled:             true,
		ForIngressGatewayGroup: true,
		ServiceType:            "LoadBalancer",
		ServiceHTTPPort:        ports.HTTP,
		ServiceHTTPSPort:       ports.TLS,
		ServiceHTTPSTargetPort: ports.TLSTarget,
	})
	return &dataplane.Dataplane{
		ServiceName:   svc.Name,
		AdminEndpoint: framework.DashboardTLSEndpoint,
		AdminKey:      f.GetAdminKey(gatewayGroupID),
	}, nil
}
