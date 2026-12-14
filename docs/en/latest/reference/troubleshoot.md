---
title: Configuration Troubleshooting
slug: /reference/apisix-ingress-controller/configuration-troubleshoot
description: Learn how to inspect and troubleshoot configuration translation and synchronization in APISIX Ingress Controller.
---

Troubleshooting is required if the applied behavior does not match expectations, such as routes not being created correctly, plugins not being applied, or services failing to route traffic.

When you apply a Kubernetes resource—whether a Gateway API, Ingress, or APISIX CRD—the Ingress Controller translates it into ADC YAML, which is then applied to the gateway.

This document explains how to inspect the translated ADC configurations in memory and check the configurations actually applied to the gateway.

## Inspect Translated ADC Configurations

APISIX Ingress Controller provides a browser-accessible debug API that displays the translated ADC configurations, derived from the last applied Gateway API, Ingress, and APISIX CRD resources, in JSON format. It helps inspect the __in-memory state before the configurations are synchronized with the gateway__.

To use the debug API, configure these values in the ingress controller's [configuration file](./configuration-file.md):

```yaml title="config.yaml"
enable_server: true             # Enable the debug API server
server_addr: "127.0.0.1:9092"   # Server address
```

These values are not yet available in the Helm chart. To apply the changes, modify the ConfigMap and restart the controller Deployment.

Once the debug API is enabled, you can access it by forwarding the controller pod’s port to your local machine:

```shell
kubectl port-forward pod/<your-apisix-ingress-controller-pod-name> 9092:9092 &
```

You can now access the debug API in browser at `127.0.0.1:9092/debug` and inspect the translated resources by resource type, such as routes and services.

## Inspect Synchronized Gateway Configurations

To inspect the configurations synchronized to the gateway, you can use the Admin API.

First, forward the Admin API's service port to your local machine:

```shell
kubectl port-forward service/apisix-admin 9180:9180 &
```

If you are using APISIX in standalone mode, you can send a request to `/apisix/admin/configs` to view all configurations synchronized to the gateway:

```shell
curl "http://127.0.0.1:9180/apisix/admin/configs" -H "X-API-KEY: ${ADMIN_API_KEY}"
```

If you are using APISIX with etcd, you can send a request to `/apisix/admin/<resource>` to view the synchronized configurations of specific resources. For instance, to view the route configuration:

```shell
curl "http://127.0.0.1:9180/apisix/admin/routes" -H "X-API-KEY: ${ADMIN_API_KEY}"
```

For reference, see [Admin API](https://apisix.apache.org/docs/apisix/admin-api/).

## GatewayProxy Is Not Synchronized Because of a Target Conflict

Each synchronization replaces everything the Ingress Controller manages on the control plane a `GatewayProxy` points to. If several `GatewayProxy` resources point to the same control plane, they would keep deleting each other's configuration, so the Ingress Controller only synchronizes one of them:

- A `GatewayProxy` referenced by a Gateway or an IngressClass takes precedence over one that is no longer referenced.
- Otherwise, the earliest created `GatewayProxy` is synchronized, with its namespace and name as the tie-breaker.

The others are not synchronized until the conflict is gone, for example because the synchronized `GatewayProxy` is deleted or points to another control plane. They report the conflict in the `DataPlaneAvailable` condition:

```yaml
status:
  conditions:
  - type: DataPlaneAvailable
    status: "False"
    reason: TargetConflict
    message: "[Service api7/api7-dp-manager:7900 gateway group default] already synced by GatewayProxy default/api7-config; this GatewayProxy is not synced while it shares a target with it"
```

Two `GatewayProxy` resources share a target when they reference the same Service and port, or list the same endpoint. Endpoints with different path prefixes, such as `https://admin.example.com/prod` and `https://admin.example.com/staging`, are different targets. An endpoint without a path prefix whose host is a Service DNS name in the default cluster domain, such as `http://apisix-admin.apisix.svc:9180` or `http://apisix-admin.apisix.svc.cluster.local:9180`, is the same target as a reference to that Service. With API7 Enterprise, a gateway group admin key confines a `GatewayProxy` to its gateway group, so `GatewayProxy` resources using admin keys of different gateway groups do not share a target even if they point to the same control plane.

The admission webhook rejects creating a `GatewayProxy` that shares a target with an existing one, as well as updates that introduce such a conflict.

To resolve the conflict, point every Gateway and IngressClass that should share the control plane and gateway group to a single `GatewayProxy`.
