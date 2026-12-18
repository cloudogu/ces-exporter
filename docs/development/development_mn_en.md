# CES exporter for Multinode CES
The `ces-exporter` for Multinode CES is a CES component that provides the data of the Multinode CES instance for migration to another Multinode CES instance.

## Migration procedure
The basic migration process from one multinode CES instance to another multinode CES instance is described in the following diagram:
[Migration CES MN -> CES MN](https://docs.cloudogu.com/en/ecosystem/development-manual/core-function/automatic-migration/reference/migration_flow#migration-ces-mn---ces-mn)

## API of the CES exporter
The API of the `ces-exporter` is described in the following OpenAPI specification: [openapi.yaml](./openapi.yaml)

### Second API generation (`/v2`)
The routes under `/v2` exist only on Multinode instances. Classic answers them with 404. They require the same API key as the other routes. They cover V2 dogus, V3 dogus and components marked for migration. For volume exports, [PVC discovery](./discovery_en.md) identifies the PVCs and the admission webhook injects the sidecars. Configuration requests read directly from the exporter namespace independently of export mode.

| Route | Purpose | Response |
|---|---|---|
| `GET /v2/resources` | Inventory of all dogus and components | Category and version of each entry |
| `GET /v2/configuration/{ownerType}/{ownerName}` | Configuration of a V3 dogu or a component marked with `stateful-component=true` | ConfigMaps and Secrets. Regular component resources require `backup-scope`. Associated credential Secrets are exported even without the label. Dogu responses also include `doguValues` |
| `GET /v2/export/{ownerType}/{ownerName}` | Migration PVCs of one owner | Export endpoint and path in the sidecar (`/export/<pvcName>`) of each PVC |
| `GET /v2/export/mode` | Readiness of the export mode | `active` when the export mode is enabled in the webhook ConfigMap and every export Pod is `Ready` with an injected sidecar. Otherwise `inactive` with the first reason |
| `POST /v2/export/{ownerType}/{ownerName}/{endpointId}` | Switch to an export endpoint | Exporter port after a successful check, otherwise 503 |

#### Endpoint ID
An export endpoint is the source Pod that exports one or more PVCs. Its ID is derived from the workload on every request:

| Workload | Endpoint ID |
|---|---|
| Deployment, shared by all replicas | `deployment.<name>` |
| StatefulSet, one per replica | `statefulset.<name>.<ordinal>` |

An ID longer than 63 characters is shortened with a hash. The webhook sets the same ID as the label `k8s.cloudogu.com/exporter-endpoint` on the injected Pod.

#### Switch
The switch replaces the whole selector of the Service `ces-exporter-dogu-exporter` with `k8s.cloudogu.com/exporter-endpoint: <endpointId>`. Dogu and component Services stay unchanged. Several endpoints of one owner are switched one after another.

This uses server-side apply (field manager `ces-exporter`, forced), so concurrent switches do not run into version conflicts. Concurrent calls are not locked: the last one wins.

#### Check
Right after the switch, the previous sidecar may still answer. The route therefore reads the SSH banner through the in-cluster gateway until its last word is exactly the requested ID. The webhook passes each sidecar its endpoint ID as `DOGU_NAME`, and the sidecar image appends this value to the banner. This proves identity and readiness over the actual path.

The first check runs after 100 ms, the next ones at doubling intervals of at most 1 s. In total the route waits at most 10 s, as long as the former sidecar wait of the first API generation.

### First API generation on Multinode
The routes without prefix keep their contract, but on Multinode they use the same provisioning through the admission webhook as `/v2`. The export mode of the dogu operator (`status.exportMode`) is no longer evaluated. Sources that still use it need an older exporter version.

- `GET /export/mode` returns `isActive: true` exactly when `GET /v2/export/mode` reports `active`.
- `POST /export/dogu/{doguName}` resolves the export endpoint of the V2 dogu from the inventory and switches like `/v2`. It must be exactly one endpoint. An unknown dogu, a V3 dogu, or a dogu with no or several endpoints results in 500. V3 dogus and components are exported through `/v2`.
- `GET /export/dogu` returns the V2 dogu whose endpoint the Service currently selects. If it selects none, the route answers with 404.
- The Service `ces-exporter-dogu-exporter` initially selects no Pod (`k8s.cloudogu.com/exporter-endpoint: none`).

## Development in the DEV CES cluster
To test the `ces-exporter` component in a CES cluster, the following make targets can be used:

### ApiKey
The API of the `ces-exporter` requires an ApiKey. This must be provided as a secret.
The Make target `make apikey-secret` can be used for development.
This creates the secret `ces-exporter-api` with the ApiKey from the environment variable `EXPORTER_API_KEY`.
This environment variable can also be specified in the `.env` file.

### Importer SSH public key
To give the `ces-importer` access to the data of the `ces-exporter`, the SSH public key of the `ces-importer` must be stored in the `ces-exporter`.
The SSH-PublicKey in the Exporter-SideCar-Container to the Dogus is used to grant access to the volume data of the Dogus.

When installing the `ces-exporter`, the ConfigMap `ces-importer-public-key` is created with the PublicKey.
The environment variable `IMPORTER_PUBLIC_KEY` can be used for development.
The value of this variable is templated in the `values.yaml`.
This environment variable can also be specified in the `.env` file.

### Dependencies

#### Exposition-CRD
To expose the exporter port, the component creates an Exposition-CR in the source system.
This requires the corresponding CustomResourceDefinition to be installed.

```bash
# Installs the Exposition-CRD
 helm install k8s-exposition-crd oci://registry.cloudogu.com/k8s/k8s-exposition-crd --version 1.0.0 --namespace ecosystem
```

or via component-yaml:
```yaml
apiVersion: k8s.cloudogu.com/v1
kind: Component
metadata:
  name: k8s-exposition-crd
spec:
  name: k8s-exposition-crd
  namespace: k8s
  version: 1.0.0
```

#### K8s-Service-Discovery
Ensure that the K8s-Service-Discovery is installed in a version >= 6.1.0 and configured for exposition-CRs, so that the ssh port of the exporter will get needed resources.

```yaml
apiVersion: k8s.cloudogu.com/v1
kind: Component
metadata:
  name: k8s-service-discovery
  namespace: ecosystem
spec:
  name: k8s-service-discovery
  namespace: k8s
  version: 6.1.0
  valuesYamlOverwrite: |-
    exposition:
      discoverExpositionCR: true
```

#### K8s-Ces-Gateway
The K8s-Ces-Gateway is required to expose the exporter ssh port. This is statically configured in the version `3.3.3` and above.

```yaml
apiVersion: k8s.cloudogu.com/v1
kind: Component
metadata:
  name: k8s-ces-gateway
  namespace: ecosystem
spec:
  name: k8s-ces-gateway
  namespace: k8s
  version: 3.3.3
```

### Installation via helm

```bash
# Installs the Helm chart from ces-exporter in the cluster (without the CES component)
make helm-apply
```

```bash
# Deletes the helmet chart of ces-exporter from the cluster (without the CES component)
make helm-delete
```

### Installation as component

```bash
# Installs ces-exporter in the cluster
make component-apply
```

```bash
# Deletes ces-exporter from the cluster
make component-delete
```

```bash
# Deletes ces-exporter from the cluster and then reinstalls it
make component-reinstall
```
