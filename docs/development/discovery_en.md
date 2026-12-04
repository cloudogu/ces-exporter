# Discovery for CES migration

During migration, data from the source cluster must reach the corresponding storage in the target cluster. Discovery answers two questions. Which storage belongs to the selected Dogus and components? Which storage does a particular Pod use?

In Kubernetes, a Pod refers to its persistent storage through a PersistentVolumeClaim (PVC). Discovery reads the resources in the cluster and provides the resulting associations as an inventory.

## How Discovery builds the inventory

For V3 Dogus and components, Discovery follows the chain **Dogu or component → workload → PVC**. A workload such as a Deployment or StatefulSet describes which Pods should run and which PVCs they use. Discovery reads this description and finds existing PVCs even when the workload is scaled to zero Pods. For V2, Discovery reads the data PVC directly using the name of the Dogu custom resource (CR).

### Dogu V2

Discovery starts with the Dogu CR, the Kubernetes object that the Dogu Operator uses to manage a Dogu. The V2 path applies when `spec.doguApiVersion` is set to `v2` or is empty. If the V3beta1 API endpoint is absent, Discovery reads the Dogu CRs through the V2 endpoint.

The data PVC must have the same name as the Dogu CR (`metadata.name`). It appears in the inventory even without a workload. The `dogu.name` label on the PVC is optional. Conflicting owner labels cause an error. Discovery adds the associated workloads and the Pods observed for them.

### Dogu V3

Discovery starts with a Dogu CR that has `spec.doguApiVersion: v3`. The `k8s.cloudogu.com/dogu.name` label on the workload refers to the CR name or the short name from `spec.name`. For example, if the Nexus application StatefulSet and its PostgreSQL StatefulSet refer to the same Dogu, both belong to the same Dogu CR in the inventory.

For an explicitly referenced PVC, the manifest of the latest Helm revision with status `deployed` must declare both the workload and the PVC. Discovery finds the revision using the workload's Helm annotations. For a StatefulSet, the PVC template establishes the provenance of each replica's claim. The inventory also includes existing claims from former replicas outside the current desired range.

### Components

The `k8s.cloudogu.com/stateful-component: "true"` label on the Component object makes the component eligible for migration. Discovery associates a workload with the component using its `k8s.cloudogu.com/component.name` label. The Helm release can also establish the association if its name matches the component's `spec.name` and its manifest contains the workload.

Explicit PVC references and StatefulSet PVC templates follow the same provenance rules as V3 Dogus. An existing PVC must also carry the `k8s.cloudogu.com/backup-scope` label. If the PVC is missing, the label in the Helm manifest or PVC template indicates whether migration expects the claim. For example, Discovery can associate the LOP-IdP LDAP volume even when the PVC itself lacks the component name.

## Namespace and Pod queries

The **namespace query** (`Inventory`) returns the selected Dogus and components with their PVCs. When several workloads use the same PVC, one inventory entry lists all associated workloads. An inventory without PVCs can still contain Dogus or components.

The **Pod query** (`ResolvePod`) returns the selected PVCs for a specific Pod and their volume names from `spec.volumes`. It uses the current workload definition. You can pass the Pod to the library before Kubernetes stores it.

If an expected PVC is missing, the ownership evidence conflicts, or a required API call fails, the query returns an error without partial results. Discovery considers Deployments and StatefulSets and silently skips other workload types.

### Technical workflow

#### Inventory for a namespace

1. **Set the query scope and read owners.** `Inventory` validates the namespace and categories. When you omit the category, Discovery considers V2 Dogus, V3 Dogus, and Components. It reads only the Dogu and Component CRs needed for the selection. For Components, it also checks whether `spec.deployNamespace` is empty or matches the queried namespace. It always uses the CR's `metadata.name` as the owner name. The short Dogu name and a component's Helm release name can serve as additional names for matching.
2. **Read V2 data PVCs directly.** For each V2 Dogu, Discovery uses a `Get` request for the PVC with the same name as the CR. If the claim is missing, the Dogu initially appears in the inventory without a PVC. Discovery expects the data PVC, and reports an error if it is missing, only when an associated supported workload explicitly references it.
3. **Associate Deployments and StatefulSets with owners.** As soon as there is at least one owner, Discovery lists Deployments and StatefulSets in the namespace. It examines their current Pod templates and, for StatefulSets, their `volumeClaimTemplates`. Discovery matches V2 workloads using the `dogu.name` label on the workload or its Pod template, or through a reference to a V2 Dogu CR. For V3 Dogus and Components, the label and Helm rules described above apply. Discovery skips workloads without a matching owner. Multiple matching owners produce `ErrConflictingOwnership`.
4. **Find PVCs from references and templates.** Explicit mounts appear in `spec.template.spec.volumes` and identify the PVC in `persistentVolumeClaim.claimName`. For V2, only the data PVC qualifies. For V3 and Components, an explicit mount qualifies only if the workload has an annotation referring to a Helm release in the same namespace and the release manifest contains both the workload and the PVC. Discovery reads the relevant revision from a Secret. For `volumeClaimTemplates`, it lists the PVCs once per query and looks for names of the form `<template>-<statefulset>-<ordinal>`. It serves subsequent reads of already loaded PVCs or Helm manifests from the cache for the current query.
5. **Validate and merge PVCs.** Discovery checks any owner labels and applicable Helm annotations. For PVCs created from templates, it also checks any StatefulSet references, including the UID. For Components, an existing PVC qualifies only if it carries the `k8s.cloudogu.com/backup-scope` label. Missing expected PVCs, conflicting associations, or selected PVCs with `volumeMode: Block` cause an error. Each PVC has a key made up of the owner type, CR name, and PVC name. The entry records the associated workloads with their desired replica counts and, for PVCs created from templates, the replica ordinal.
6. **Add observed Pods.** If at least one selected PVC has a discovered workload, Discovery lists the Pods in the namespace. It links a Pod to the PVC entry when the Pod references that PVC and its controller reference resolves to the UID of the discovered workload. Discovery sorts the final list by PVC name.

Consider a StatefulSet named `db` with the template `data`, a starting ordinal of `2`, and two desired replicas. The expected range includes `data-db-2` and `data-db-3`. An existing `data-db-0` that meets the criteria can also appear in the inventory. For a V3 Dogu, a missing `data-db-3` still results in `ErrMissingClaim`.

#### Volumes for a single Pod

1. **Follow the controller.** `ResolvePod` ends the search early if the Pod has no PVC-backed volumes. Otherwise, Discovery follows the Pod's controller reference in `metadata.ownerReferences`. It reads a StatefulSet directly. For a Deployment Pod, it goes through the ReplicaSet to reach the Deployment. At each step, Discovery checks the stored UID against the object it reads to avoid matching a newly created controller with the same name. The selection is empty for other controller types and for standalone ReplicaSets.
2. **Limit the selection to the Pod.** Discovery matches the current workload to the selected Dogus or Components and applies the same PVC rules. It considers only PVCs that the Pod references. For example, for `db-3`, only `data-db-3` can qualify from the `data` template. This query skips the StatefulSet's other ordinals.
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

Use `--format` to select the output format for namespace and Pod queries. By default, or with `--format json`, the CLI returns a JSON array. `--format yaml` returns the same data as a YAML list. `--format list` displays a readable table with column headers. The PVC table contains one row per PVC and associated workload. PVCs without a workload get their own row. The Pod table contains one row per selected volume.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3 --format list
```
