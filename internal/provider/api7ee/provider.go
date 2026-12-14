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
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	networkingv1 "k8s.io/api/networking/v1"
	networkingv1beta1 "k8s.io/api/networking/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	adctypes "github.com/apache/apisix-ingress-controller/api/adc"
	"github.com/apache/apisix-ingress-controller/api/v1alpha1"
	apiv2 "github.com/apache/apisix-ingress-controller/api/v2"
	adcclient "github.com/apache/apisix-ingress-controller/internal/adc/client"
	"github.com/apache/apisix-ingress-controller/internal/adc/translator"
	"github.com/apache/apisix-ingress-controller/internal/controller/label"
	"github.com/apache/apisix-ingress-controller/internal/controller/status"
	"github.com/apache/apisix-ingress-controller/internal/manager/readiness"
	"github.com/apache/apisix-ingress-controller/internal/provider"
	"github.com/apache/apisix-ingress-controller/internal/provider/common"
	"github.com/apache/apisix-ingress-controller/internal/types"
	"github.com/apache/apisix-ingress-controller/internal/utils"
	pkgutils "github.com/apache/apisix-ingress-controller/pkg/utils"
)

const (
	ProviderTypeAPI7EE = "api7ee"

	RetryBaseDelay = 1 * time.Second
	RetryMaxDelay  = 1000 * time.Second
)

type api7eeProvider struct {
	translator *translator.Translator

	updater         status.Updater
	statusUpdateMap map[string]map[types.NamespacedNameKind][]string

	readier readiness.ReadinessManager

	provider.Options

	syncCh chan struct{}

	startUpSync atomic.Bool

	client *adcclient.Client
	log    logr.Logger
}

func New(log logr.Logger, updater status.Updater, readier readiness.ReadinessManager, opts ...provider.Option) (provider.Provider, error) {
	o := provider.Options{}
	o.ApplyOptions(opts)
	if o.DefaultBackendMode == "" {
		o.DefaultBackendMode = ProviderTypeAPI7EE
	}

	cli, err := adcclient.New(log, o.DefaultBackendMode, o.SyncTimeout)
	if err != nil {
		return nil, err
	}

	return &api7eeProvider{
		client:     cli,
		Options:    o,
		translator: translator.NewTranslator(log, o.ListenerPortMatchMode),
		updater:    updater,
		readier:    readier,
		syncCh:     make(chan struct{}, 1),
		log:        log.WithName("provider"),
	}, nil
}

func (d *api7eeProvider) Register(pathPrefix string, mux *http.ServeMux) {
	d.client.ADCDebugProvider.SetupHandler(pathPrefix, mux)
}

func (d *api7eeProvider) Update(ctx context.Context, tctx *provider.TranslateContext, obj client.Object) error {
	d.log.V(1).Info("updating object", "object", obj)
	var (
		result        *translator.TranslateResult
		resourceTypes []string
		err           error
	)

	rk := utils.NamespacedNameKind(obj)

	switch t := obj.(type) {
	case *gatewayv1.HTTPRoute:
		result, err = d.translator.TranslateHTTPRoute(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "service")
	case *gatewayv1.TCPRoute:
		result, err = d.translator.TranslateTCPRoute(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, adctypes.TypeService)
	case *gatewayv1.UDPRoute:
		result, err = d.translator.TranslateUDPRoute(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, adctypes.TypeService)
	case *gatewayv1.TLSRoute:
		result, err = d.translator.TranslateTLSRoute(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, adctypes.TypeService)
	case *gatewayv1.GRPCRoute:
		result, err = d.translator.TranslateGRPCRoute(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "service")
	case *gatewayv1.Gateway:
		result, err = d.translator.TranslateGateway(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "global_rule", "ssl", "plugin_metadata")
	case *networkingv1.Ingress:
		result, err = d.translator.TranslateIngress(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "service", "ssl")
	case *v1alpha1.Consumer:
		result, err = d.translator.TranslateConsumerV1alpha1(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "consumer")
	case *networkingv1.IngressClass:
		result, err = d.translator.TranslateIngressClass(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "global_rule", "plugin_metadata")
	case *networkingv1beta1.IngressClass:
		cp := pkgutils.ConvertToIngressClassV1(t.DeepCopy())
		result, err = d.translator.TranslateIngressClass(tctx, cp)
		resourceTypes = append(resourceTypes, "global_rule", "plugin_metadata")
	case *apiv2.ApisixRoute:
		result, err = d.translator.TranslateApisixRoute(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "service")
	case *apiv2.ApisixGlobalRule:
		result, err = d.translator.TranslateApisixGlobalRule(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "global_rule")
	case *apiv2.ApisixTls:
		result, err = d.translator.TranslateApisixTls(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "ssl")
	case *apiv2.ApisixConsumer:
		result, err = d.translator.TranslateApisixConsumer(tctx, t.DeepCopy())
		resourceTypes = append(resourceTypes, "consumer")
	case *v1alpha1.GatewayProxy:
		return d.updateConfigForGatewayProxy(tctx, t)
	}
	if err != nil {
		return err
	}
	if result == nil {
		return nil
	}

	configs, err := d.buildConfig(tctx, rk)
	if err != nil {
		return err
	}

	if len(configs) == 0 {
		return nil
	}

	nnk := utils.NamespacedNameKind(obj)

	task := adcclient.Task{
		Key:           nnk,
		Name:          nnk.String(),
		Labels:        label.GenLabel(obj),
		Configs:       configs,
		ResourceTypes: resourceTypes,
		Resources: &adctypes.Resources{
			GlobalRules:    result.GlobalRules,
			PluginMetadata: result.PluginMetadata,
			Services:       result.Services,
			SSLs:           result.SSL,
			Consumers:      result.Consumers,
		},
	}

	if !d.startUpSync.Load() {
		d.log.V(1).Info("startup synchronization not completed, skip sync", "object", obj)
		return d.client.UpdateConfig(ctx, task)
	}

	return d.client.Update(ctx, task)
}

func (d *api7eeProvider) Delete(ctx context.Context, obj client.Object) error {
	nnk := utils.NamespacedNameKind(obj)
	d.log.V(1).Info("deleting object", "object", nnk)

	if _, ok := obj.(*v1alpha1.GatewayProxy); ok {
		d.removeGatewayProxyConfig(nnk, true)
		return nil
	}

	var resourceTypes []string
	var labels map[string]string
	var handsOverTargets bool
	switch obj.(type) {
	case *gatewayv1.HTTPRoute, *apiv2.ApisixRoute, *gatewayv1.GRPCRoute, *gatewayv1.TCPRoute, *gatewayv1.UDPRoute, *gatewayv1.TLSRoute:
		resourceTypes = append(resourceTypes, "service")
		labels = label.GenLabel(obj)
	case *gatewayv1.Gateway:
		// Gateways sharing a GatewayProxy only own their own certificates.
		resourceTypes = append(resourceTypes, "ssl")
		labels = label.GenLabel(obj)
	case *networkingv1.Ingress:
		resourceTypes = append(resourceTypes, "service", "ssl")
		labels = label.GenLabel(obj)
	case *v1alpha1.Consumer:
		resourceTypes = append(resourceTypes, "consumer")
		labels = label.GenLabel(obj)
	case *networkingv1.IngressClass, *networkingv1beta1.IngressClass:
		// delete all resources
		handsOverTargets = d.client.HasTargetConflicts()
	case *apiv2.ApisixGlobalRule:
		resourceTypes = append(resourceTypes, "global_rule")
		labels = label.GenLabel(obj)
	case *apiv2.ApisixTls:
		resourceTypes = append(resourceTypes, "ssl")
		labels = label.GenLabel(obj)
	case *apiv2.ApisixConsumer:
		resourceTypes = append(resourceTypes, "consumer")
		labels = label.GenLabel(obj)
	}

	err := d.client.Delete(ctx, adcclient.Task{
		Key:           nnk,
		Name:          nnk.String(),
		Labels:        labels,
		ResourceTypes: resourceTypes,
	})
	if handsOverTargets {
		d.syncNotify()
	}
	if err != nil {
		return err
	}
	if _, ok := obj.(*gatewayv1.Gateway); ok {
		// The scoped sync above only covers SSLs; push the rest of the proxy snapshot,
		// including the Gateway's evicted global rule and plugin metadata.
		d.syncNotify()
	}
	return nil
}

func (d *api7eeProvider) Start(ctx context.Context) error {
	d.readier.WaitReady(ctx, 5*time.Minute)

	d.startUpSync.Store(true)
	d.log.Info("Performing startup synchronization")
	if err := d.sync(ctx); err != nil {
		d.log.Error(err, "failed to sync for startup")
	}

	initalSyncDelay := d.InitSyncDelay
	if initalSyncDelay > 0 {
		time.AfterFunc(initalSyncDelay, func() {
			if err := d.sync(ctx); err != nil {
				d.log.Error(err, "failed to sync for startup")
				return
			}
		})
	}

	// A zero SyncPeriod only disables the periodic sync; syncCh still carries changes
	// that the scoped syncs cannot push, such as an evicted Gateway's plugins.
	var tick <-chan time.Time
	if d.SyncPeriod > 0 {
		ticker := time.NewTicker(d.SyncPeriod)
		defer ticker.Stop()
		tick = ticker.C
	}

	retrier := common.NewRetrier(common.NewExponentialBackoff(RetryBaseDelay, RetryMaxDelay))

	for {
		select {
		case <-d.syncCh:
		case <-retrier.C():
		case <-tick:
		case <-ctx.Done():
			return nil
		}

		if err := d.sync(ctx); err != nil {
			d.log.Error(err, "failed to sync")
			retrier.Next()
		} else {
			retrier.Reset()
		}
	}
}

func (d *api7eeProvider) syncNotify() {
	select {
	case d.syncCh <- struct{}{}:
	default:
	}
}

func (d *api7eeProvider) sync(ctx context.Context) error {
	statusesMap, err := d.client.Sync(ctx)
	configs, conflicts := d.client.LastSyncTargetConflicts()
	d.handleADCExecutionErrors(statusesMap, conflicts)
	common.ReportTargetConflicts(d.updater, configs, conflicts)
	return err
}

// handleADCExecutionErrors updates resource status from a full sync. The resources of a
// config skipped for a target conflict were not synced, so their recorded errors are kept.
func (d *api7eeProvider) handleADCExecutionErrors(
	statusesMap map[string]types.ADCExecutionErrors,
	skipped map[string]common.TargetConflict,
) {
	statusUpdateMap := d.resolveADCExecutionErrors(statusesMap)
	for configName := range skipped {
		var key types.NamespacedNameKind
		if err := key.FromString(configName); err != nil {
			continue
		}
		for resourceKey, msgs := range d.statusUpdateMap[configName] {
			// A resource moved to another config is no longer this config's to report.
			if _, owned := d.client.ConfigManager.Get(resourceKey)[key]; !owned {
				continue
			}
			if statusUpdateMap[configName] == nil {
				statusUpdateMap[configName] = map[types.NamespacedNameKind][]string{}
			}
			statusUpdateMap[configName][resourceKey] = msgs
		}
	}
	d.handleStatusUpdate(statusUpdateMap)
	d.log.V(1).Info("handled ADC execution errors", "status_record", statusesMap, "status_update", statusUpdateMap)
}

func (d *api7eeProvider) NeedLeaderElection() bool {
	return true
}

// updateConfigForGatewayProxy update config for all referrers of the GatewayProxy
func (d *api7eeProvider) removeGatewayProxyConfig(nnk types.NamespacedNameKind, deleted bool) {
	handsOverTargets := d.client.HasTargetConflicts()
	d.client.RemoveGatewayProxyConfig(nnk, deleted)
	if handsOverTargets {
		d.syncNotify()
	}
}

func (d *api7eeProvider) updateConfigForGatewayProxy(tctx *provider.TranslateContext, gp *v1alpha1.GatewayProxy) error {
	config, err := d.translator.TranslateGatewayProxyToConfig(tctx, gp, d.DefaultResolveEndpoints)
	if err != nil {
		return err
	}

	nnk := utils.NamespacedNameKind(gp)
	if config == nil {
		d.removeGatewayProxyConfig(nnk, false)
		return nil
	}
	referrers := tctx.GatewayProxyReferrers[utils.NamespacedName(gp)]
	d.client.ConfigManager.SetConfigRefs(nnk, referrers)
	d.client.ConfigManager.UpdateConfig(nnk, *config)
	d.syncNotify()
	return nil
}

func (d *api7eeProvider) buildConfig(tctx *provider.TranslateContext, nnk types.NamespacedNameKind) (map[types.NamespacedNameKind]adctypes.Config, error) {
	configs := make(map[types.NamespacedNameKind]adctypes.Config, len(tctx.ResourceParentRefs[nnk]))
	for _, gp := range tctx.GatewayProxies {
		config, err := d.translator.TranslateGatewayProxyToConfig(tctx, &gp, d.DefaultResolveEndpoints)
		if err != nil {
			return nil, err
		}
		configs[utils.NamespacedNameKind(&gp)] = *config
	}
	return configs, nil
}
