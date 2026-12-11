# Discovery for CES migration

During migration, data from the source cluster must reach the corresponding storage in the target cluster. Discovery answers two questions. Which storage belongs to the selected Dogus and components? Which storage does a particular Pod use?

In Kubernetes, a Pod refers to its persistent storage through a PersistentVolumeClaim (PVC). Discovery reads the resources in the cluster and provides the resulting associations as an inventory.

## How Discovery builds the inventory

Discovery starts from the Dogu and Component CRs. Depending on the category, it reads the PVC directly, uses the reported volume status, or follows PVC references from the associated workloads.

### Dogu V2

Discovery starts with the Dogu CR, the Kubernetes object that the Dogu Operator uses to manage a Dogu. The V2 path applies when `spec.doguApiVersion` is set to `v2` or is empty. If the V3beta1 API endpoint is absent, Discovery reads the Dogu CRs through the V2 endpoint.

The data PVC must have the same name as the Dogu CR (`metadata.name`). It appears in the inventory even without a workload. The `dogu.name` label on the PVC is optional. Conflicting owner labels cause an error. Discovery adds the associated workloads and the Pods observed for them.

### Dogu V3

For a Dogu CR with `spec.doguApiVersion: v3`, `status.volumeStatus` establishes the association. `claimName` identifies the PVC and `mountedBy` identifies the associated Deployments or StatefulSets. The `state` field has no effect on selection. A PVC can appear in the inventory without a workload.

### Components

The `k8s.cloudogu.com/stateful-component: "true"` label makes the Component eligible for migration. A Kubernetes label selector finds its Deployments and StatefulSets by `k8s.cloudogu.com/component.name`. The label value matches the Component's `spec.name` or `metadata.name`.

Discovery follows explicit PVC references in the Pod template and StatefulSet claim templates. An existing PVC must carry the `k8s.cloudogu.com/backup-scope` label. Discovery skips missing explicit references because their labels are unavailable. A missing PVC for a desired replica results in an error when its claim template carries the label. Existing labeled PVCs from inactive replicas are included.

## Namespace, owner and Pod queries

The **namespace query** (`Inventory`) returns the selected Dogus and components with their PVCs. When several workloads use the same PVC, one inventory entry lists all associated workloads. An inventory without PVCs can still contain Dogus or components.

The **owner query** (`InventoryForOwner`) takes the namespace, owner type (`dogu` or `component`) and CR name (`metadata.name`). It collects PVCs and workloads for that owner. An absent or ineligible owner yields an empty inventory. An eligible owner appears in the result even if it has no PVCs.

The **Pod query** (`ResolvePod`) returns the selected PVCs for a specific Pod and their volume names from `spec.volumes`. It uses the current workload definition. You can pass the Pod to the library before Kubernetes stores it.

If an expected PVC is missing, the ownership evidence conflicts, or a required API call fails, the query returns an error without partial results. Discovery considers Deployments and StatefulSets and silently skips other workload types.

### Technical workflow

#### Inventory for a namespace

1. **Set the query scope and read owners.** `Inventory` validates the namespace and categories. With no categories specified, it considers V2 Dogus, V3 Dogus, and Components. It checks whether each Component's `spec.deployNamespace` is empty or matches the queried namespace.
2. **Read workloads and PVCs.** For V2, Discovery associates the directly read data PVC with workloads using the `dogu.name` label or a reference to the Dogu CR. For V3, Discovery reads the resources named in `volumeStatus`. For Components, it uses the workload selector and resolves claim templates using PVC names of the form `<template>-<statefulset>-<ordinal>`.
3. **Validate and merge PVCs.** Discovery checks any owner labels and, for claims created from templates, any StatefulSet references including the UID. The PVC key combines the owner type, CR name, and PVC name. The entry records each associated workload's desired replica count and the replica ordinal for claims created from templates.
4. **Add observed Pods.** Discovery associates a Pod when it references the PVC and its controller reference resolves to the UID of the discovered workload. Discovery sorts the final list by PVC name.

#### Volumes for a single Pod

1. **Follow the controller.** `ResolvePod` ends the search early if the Pod has no PVC-backed volumes. Otherwise, Discovery follows the Pod's controller reference in `metadata.ownerReferences`. It reads a StatefulSet directly. For a Deployment Pod, it goes through the ReplicaSet to reach the Deployment. At each step, Discovery checks the stored UID against the object it reads to avoid matching a newly created controller with the same name. The selection is empty for other controller types and for standalone ReplicaSets.
2. **Limit the selection to the Pod.** Discovery considers only PVCs that the Pod references. For V3, the PVC must appear in `volumeStatus` and `mountedBy` must identify the current workload. For a Component StatefulSet, Discovery checks only the template claim for the Pod's ordinal.
3. **Return volume names.** For each selected PVC, Discovery returns the corresponding name from `pod.spec.volumes[].name`. If two volumes in the Pod refer to the same selected PVC, the result contains both volume names in the order they appear in the Pod.

## Run Discovery from the command line

The CLI uses the same library and reads resources in the cluster through a Kubernetes context.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3
```

Replace `ces-test` with your Kubernetes context. Use `--category doguv2` or `--category component` to check the other paths. You can pass `--category` more than once. If you omit it, the CLI queries all three categories.

Use `--pod <name>` to query the volumes of an existing Pod in the cluster.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --pod nexus-0
```

### Output format

Use `--format` to select JSON (the default), YAML, or a table (`list`). In JSON and YAML, namespace queries return a list of PVCs. Pod queries return an object with `volumes` and include `workload` when volumes are selected. StatefulSets also include `ordinal`. The PVC table contains one row per PVC and associated workload. PVCs without a workload get their own row. The Pod table contains one row per selected volume with the workload and ordinal.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3 --format list
```
