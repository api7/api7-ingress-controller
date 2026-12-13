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
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	adctypes "github.com/apache/apisix-ingress-controller/api/adc"
	"github.com/apache/apisix-ingress-controller/api/v1alpha1"
	"github.com/apache/apisix-ingress-controller/internal/controller/status"
	cutils "github.com/apache/apisix-ingress-controller/internal/controller/utils"
	"github.com/apache/apisix-ingress-controller/internal/types"
)

const (
	// GatewayProxyConditionDataPlaneAvailable reports whether the GatewayProxy is synced
	// to its data plane. It is only written for a target conflict for now.
	GatewayProxyConditionDataPlaneAvailable = "DataPlaneAvailable"
	// GatewayProxyReasonTargetConflict means the GatewayProxy is not synced because
	// another GatewayProxy is already synced to the same target.
	GatewayProxyReasonTargetConflict = "TargetConflict"
)

// TargetConflict is why a config is not synced: Holder is already synced to Targets.
// When several holders are involved, only the first one is reported.
type TargetConflict struct {
	Holder  string
	Targets []string
}

func (c TargetConflict) Message() string {
	return fmt.Sprintf("[%s] already synced by GatewayProxy %s; this GatewayProxy is not synced while it shares a target with it",
		strings.Join(c.Targets, ", "), c.Holder)
}

// ResolveTargetConflicts picks the one config synced to each target that several configs
// write to; every other config sharing a target with it is returned, keyed by config
// name, and must not be synced, as a full sync would delete what the holder wrote.
//
// Configs referenced by a Gateway or an IngressClass go first, before configs that are
// only still around to clean up after their last referrer. Then the earliest created
// GatewayProxy wins, with the name as tie-breaker. The outcome only depends on the
// current configs, never on an earlier round, so it survives restarts and leader changes,
// and deleting the holder hands its targets to the next config in line.
//
// A config that loses claims nothing, so it does not block a third config that only
// shares a different target with it.
func ResolveTargetConflicts(
	configs map[types.NamespacedNameKind]adctypes.Config,
	inUse func(types.NamespacedNameKind) bool,
) map[string]TargetConflict {
	type candidate struct {
		key   types.NamespacedNameKind
		cfg   adctypes.Config
		inUse bool
	}
	candidates := make([]candidate, 0, len(configs))
	for key, cfg := range configs {
		if len(cfg.Targets) > 0 {
			candidates = append(candidates, candidate{key: key, cfg: cfg, inUse: inUse(key)})
		}
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.inUse != b.inUse {
			if a.inUse {
				return -1
			}
			return 1
		}
		if c := a.cfg.CreatedAt.Compare(b.cfg.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.cfg.Name, b.cfg.Name)
	})

	holders := map[string]string{}
	conflicts := map[string]TargetConflict{}
	for _, c := range candidates {
		var conflict TargetConflict
		for _, target := range c.cfg.Targets {
			holder, ok := holders[target]
			if !ok || (conflict.Holder != "" && conflict.Holder != holder) {
				continue
			}
			conflict.Holder = holder
			conflict.Targets = append(conflict.Targets, target)
		}
		if len(conflict.Targets) > 0 {
			conflicts[c.cfg.Name] = conflict
			continue
		}
		for _, target := range c.cfg.Targets {
			holders[target] = c.key.NamespacedName().String()
		}
	}
	return conflicts
}

// ReportTargetConflicts marks every GatewayProxy skipped for a target conflict, and clears
// the mark from those synced again.
func ReportTargetConflicts(updater status.Updater, configs map[types.NamespacedNameKind]adctypes.Config, conflicts map[string]TargetConflict) {
	for _, cfg := range configs {
		var gatewayProxy types.NamespacedNameKind
		if err := gatewayProxy.FromString(cfg.Name); err != nil || gatewayProxy.Kind != types.KindGatewayProxy {
			continue
		}
		conflict, conflicted := conflicts[cfg.Name]
		updater.Update(status.Update{
			NamespacedName: gatewayProxy.NamespacedName(),
			Resource:       &v1alpha1.GatewayProxy{},
			Mutator: status.MutatorFunc(func(obj client.Object) client.Object {
				cp := obj.(*v1alpha1.GatewayProxy).DeepCopy()
				if conflicted {
					meta.SetStatusCondition(&cp.Status.Conditions, metav1.Condition{
						Type:               GatewayProxyConditionDataPlaneAvailable,
						Status:             metav1.ConditionFalse,
						ObservedGeneration: cp.GetGeneration(),
						Reason:             GatewayProxyReasonTargetConflict,
						Message:            cutils.TruncateConditionMessage(conflict.Message()),
					})
					return cp
				}
				if cond := meta.FindStatusCondition(cp.Status.Conditions, GatewayProxyConditionDataPlaneAvailable); cond != nil &&
					cond.Reason == GatewayProxyReasonTargetConflict {
					meta.RemoveStatusCondition(&cp.Status.Conditions, GatewayProxyConditionDataPlaneAvailable)
				}
				return cp
			}),
		})
	}
}
