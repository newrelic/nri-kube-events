# nri-kube-events

![Version: 4.1.0](https://img.shields.io/badge/Version-4.1.0-informational?style=flat-square) ![AppVersion: 2.25.0](https://img.shields.io/badge/AppVersion-2.25.0-informational?style=flat-square)

A Helm chart to deploy the New Relic Kube Events router

**Homepage:** <https://docs.newrelic.com/docs/integrations/kubernetes-integration/kubernetes-events/install-kubernetes-events-integration>

# Helm installation

You can install this chart using [`nri-bundle`](https://github.com/newrelic/helm-charts/tree/master/charts/nri-bundle) located in the
[helm-charts repository](https://github.com/newrelic/helm-charts) or directly from this repository by adding this Helm repository:

```shell
helm repo add nri-kube-events https://newrelic.github.io/nri-kube-events
helm upgrade --install nri-kube-events/nri-kube-events -f your-custom-values.yaml
```

## Gke Autopilot
When installing this chart in a GKE Autopilot cluster, it's recommended to set resource defaults for the prometheus, and configurator containers.
If resources are not set, GKE Autopilot will assign default resource values, and you will see the following warning in the in your console:

`defaulted unspecified 'cpu' resource for containers [kube-events, forwarder]`

To avoid this warning, and having GKE Autopilot set resource values for you, you can set the following values in your `values.yaml` file.
``` yaml
resources:
   requests:
     cpu: 100m
     memory: 128Mi
forwarder:
  resources:
     requests:
       cpu: 100m
       memory: 128Mi
```

## Source Code

* <https://github.com/newrelic/nri-kube-events/>
* <https://github.com/newrelic/nri-kube-events/tree/main/charts/nri-kube-events>
* <https://github.com/newrelic/infrastructure-agent/>

## Values managed globally

This chart implements the [New Relic's common Helm library](https://github.com/newrelic/helm-charts/tree/master/library/common-library) which
means that it honors a wide range of defaults and globals common to most New Relic Helm charts.

Options that can be defined globally include `affinity`, `nodeSelector`, `tolerations`, `proxy` and others. The full list can be found at
[user's guide of the common library](https://github.com/newrelic/helm-charts/blob/master/library/common-library/README.md).

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| affinity | object | `{}` | Sets pod/node affinities. Can be configured also with `global.affinity` |
| agentHTTPTimeout | string | `"30s"` | Amount of time to wait until timeout to send metrics to the metric forwarder |
| cluster | string | `""` | Name of the Kubernetes cluster monitored. Mandatory. Can be configured also with `global.cluster` |
| containerSecurityContext | object | `{}` | Sets security context (at container level). Can be configured also with `global.containerSecurityContext` |
| customAttributes | object | `{}` | Adds extra attributes to the cluster and all the metrics emitted to the backend. Can be configured also with `global.customAttributes` |
| customSecretLicenseKey | string | `""` | In case you don't want to have the license key in you values, this allows you to point to which secret key is the license key located. Can be configured also with `global.customSecretLicenseKey` |
| customSecretName | string | `""` | In case you don't want to have the license key in you values, this allows you to point to a user created secret to get the key from there. Can be configured also with `global.customSecretName` |
| deployment.annotations | object | `{}` | Annotations to add to the Deployment. |
| dnsConfig | object | `{}` | Sets pod's dnsConfig. Can be configured also with `global.dnsConfig` |
| fedramp.enabled | bool | `false` | Enables FedRAMP. Can be configured also with `global.fedramp.enabled` |
| forwarder | object | `{}` (no limits set) | Resources for the forwarder sidecar container. |
| fullnameOverride | string | `""` | Override the full name of the release |
| hostNetwork | bool | `false` | Sets pod's hostNetwork. Can be configured also with `global.hostNetwork` When enabled, the deployment strategy is automatically set to Recreate to avoid port conflicts during upgrades. |
| images | object | See `values.yaml` | Images used by the chart for the integration and agents |
| images.agent | object | See `values.yaml` | Image for the New Relic Infrastructure Agent sidecar |
| images.integration | object | See `values.yaml` | Image for the New Relic Kubernetes integration |
| images.pullSecrets | list | `[]` | The secrets that are needed to pull images from a custom registry. |
| labels | object | `{}` | Additional labels for chart objects |
| licenseKey | string | `""` | This set this license key to use. Can be configured also with `global.licenseKey` |
| nameOverride | string | `""` | Override the name of the chart |
| nodeSelector | object | `{}` | Sets pod's node selector. Can be configured also with `global.nodeSelector` |
| nrStaging | bool | `false` | Send the metrics to the staging backend. Requires a valid staging license key. Can be configured also with `global.nrStaging` |
| objectState | object | See `values.yaml` | Object state: watch every kind that can be listed and watched, except Events, and send each object's state as an `InfrastructureEvent` through the forwarder sidecar, so `sinks.newRelicInfra` must stay enabled. Each custom attribute set through `customAttributes` or `global.customAttributes` uses one of the 254 attributes NRDB keeps per event on every object record, and the largest record already uses about 150. With object state enabled the chart refuses more than 50 custom attributes, or one named `clusterName`. |
| objectState.enabled | bool | `false` | Enable object state. The deployment then runs one replica with the `Recreate` strategy and a 90 s termination grace period, the ClusterRole gets list and watch, but not get (which would also match subresources such as nodes/proxy), on every resource (Secrets included), and a Role grants ConfigMap and Secret writes in the release namespace. With `rbac.create=false` the chart renders none of that RBAC, and you grant it yourself. This value only installs the carrier. Collection is switched at run time by the account flag `Infra_Agent/k8s_advanced_object_state_enabled`, which is off by default: while it is off the carrier sends nothing, and turning it off is the rollback; it stops collection at the next poll. The describe scraper runs the same with the flag on or off. When the flag turns on while the pod runs, the carrier starts after two polls in a row read it on (about 60 s), and at most once every 5 minutes; a pod that starts with the flag on starts at the first poll. This value cannot be a runtime flag, because what it installs cannot change at run time: the cluster-wide list and watch on every resource, Secrets included, and the one-replica `Recreate` strategy. A flag cannot grant or revoke RBAC or change the deployment strategy. |
| objectState.excludeResources | list | `[]` | Resources the carrier does not watch, as `resource.group`, or the resource alone for the core group, such as `leases.coordination.k8s.io` for a kind that changes often and is resent in full on every change. A resource excluded after it was collected is not tombstoned: its last records stay the newest. |
| objectState.maxRecordsPerSecond | int | `3200` | Upper bound on object records sent per second. The carrier groups up to 500 records, or about 1 MB, into one POST to the forwarder sidecar, which is the forwarder's own batch limit, so 3200 is about 7 POSTs a second. The bound exists to keep the startup burst from filling the forwarder's event queue; lower it if the forwarder logs that its queue is full. |
| objectState.omitCustomResourceSpecs | bool | `false` | Send custom resources (API groups other than the core group, groups without a dot, and `*.k8s.io`) with only `apiVersion`, `kind`, `metadata` and `status`, leaving out the annotations that copy the object, such as `last-applied-configuration`. Redaction outside Secrets is a heuristic that defaults to keeping a value, and a custom resource's spec can hold anything; turn this on where that is not acceptable. A spec change still sends a record, because the hash covers the whole object. |
| objectState.resendAfter | string | `"24h"` | Resend an unchanged object after this long. `"0"` turns the resend off. |
| podAnnotations | object | `{}` | Annotations to add to the pod. |
| podLabels | object | `{}` | Additional labels for chart pods |
| podSecurityContext | object | `{}` | Sets security context (at pod level). Can be configured also with `global.podSecurityContext` |
| priorityClassName | string | `""` | Sets pod's priorityClassName. Can be configured also with `global.priorityClassName` |
| proxy | string | `""` | Configures the integration to send all HTTP/HTTPS request through the proxy in that URL. The URL should have a standard format like `https://user:password@hostname:port`. Can be configured also with `global.proxy` |
| rbac.create | bool | `true` | Specifies whether RBAC resources should be created |
| resources | object | `{}` (no limits set) | Resources for the integration container. |
| scrapers | object | See `values.yaml` | Configure the various kinds of scrapers that should be run. |
| serviceAccount | object | See `values.yaml` | Settings controlling ServiceAccount creation |
| serviceAccount.create | bool | `true` | Specifies whether a ServiceAccount should be created |
| sinks | object | See `values.yaml` | Configure where will the metrics be written. Mostly for debugging purposes. |
| sinks.newRelicInfra | bool | `true` | The newRelicInfra sink sends all events to New Relic. |
| sinks.stdout | bool | `false` | Enable the stdout sink to also see all events in the logs. |
| tolerations | list | `[]` | Sets pod's tolerations to node taints. Can be configured also with `global.tolerations` |
| verboseLog | bool | `false` | Sets the debug logs to this integration or all integrations if it is set globally. Can be configured also with `global.verboseLog` |

## Maintainers

* [danielstokes](https://github.com/danielstokes)
* [dbudziwojskiNR](https://github.com/dbudziwojskiNR)
* [kondracek-nr](https://github.com/kondracek-nr)
* [kpattaswamy](https://github.com/kpattaswamy)
* [Philip-R-Beckwith](https://github.com/Philip-R-Beckwith)
* [TmNguyen12](https://github.com/TmNguyen12)
