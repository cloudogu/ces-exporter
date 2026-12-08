# CES-Exporter für Multinode CES
Der `ces-exporter` für Multinode CES ist eine CES-Komponente, die die Daten der Multinode CES-Instanz für die Migration in eine andere Multinode CES-Instanz bereitstellt.

## Ablauf der Migration
Der grundlegende Ablauf der Migration von einer Multinode CES-Instanz in eine andere Multinode CES-Instanz ist im folgenden Diagram beschrieben:
[Migration CES MN -> CES MN](https://docs.cloudogu.com/en/ecosystem/development-manual/core-function/automatic-migration/reference/migration_flow#migration-ces-mn---ces-mn)

## API des CES-Exporters
Die API des `ces-exporter` ist in der folgenden OpenAPI-Spezifikation beschrieben: [openapi.yaml](./openapi.yaml) 

## Entwicklung im DEV CES-Cluster
Um die `ces-exporter` Komponente in einem CES-Cluster zu testen, können die folgenden Make-Targets verwendet werden:

### ApiKey
Die API des `ces-exporter` benötigt einen ApiKey. Dieser muss als Secret bereitgestellt werden.
Für die Entwicklung kann dafür das Make-Target `make apikey-secret` verwendet werden.
Dieses erstellt das Secret `ces-exporter-api` mit dem ApiKey aus der Umgebungsvariable `EXPORTER_API_KEY`.
Diese Umgebungsvariable kann auch im `.env`-File angegeben werden.

### Importer SSH Public-Key
Damit der `ces-importer` Zugriff auf die Daten des `ces-exporter` bekommt muss der SSH-PublicKey des `ces-importer` 
im `ces-exporter` hinterlegt werden.
Der SSH-PublicKey in den Exporter-SideCar-Container an den Dogus verwendet, um Zugriff auf die Volume-Daten des Dogus zu gewähren.

Bei der Installation des `ces-exporter` wird die ConfigMap `ces-importer-public-key` mit den PublicKey erstellt. 
Für die Entwicklung kann die Umgebungsvariable `IMPORTER_PUBLIC_KEY` verwendet werden. 
Der Wert dieser Variable wird in die `values.yaml` getemplatet.
Diese Umgebungsvariable kann auch im `.env`-File angegeben werden.

### Abhängigkeiten

#### Exposition-CRD
Um den Exporter-Port freigeben zu können, erstellt die Komponente im Quellsystem einen Exposition-CR.
Hierfür muss auch die entprechende CRD installiert sein.

```bash
# Installiert die Exposition-CRD
 helm install k8s-exposition-crd oci://registry.cloudogu.com/k8s/k8s-exposition-crd --version 1.0.0 --namespace ecosystem
```

oder mittels einer Komponenten-yaml:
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
Stelle sicher, dass die K8s-Service-Discovery in einer Version >= 6.1.0 installiert und für Exposition-CRs konfiguriert ist, damit der SSH-Port des Exporters die erforderlichen Ressourcen erhält.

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
Das K8s-Ces-Gateway wird benötigt, um den SSH-Port des Exporters freizugeben. Dies ist ab Version `3.3.3` statisch konfiguriert.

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

### Installation per Helm

```bash
# Installiert das Helm-Chart von ces-exporter im Cluster (ohne die CES-Komponente)
make helm-apply
```

```bash
# Löscht das Helm-Chart von ces-exporter aus dem Cluster (ohne die CES-Komponente)
make helm-delete
```

### Installation als Component

```bash
# Installiert ces-exporter im Cluster
make component-apply
```

```bash
# Löscht ces-exporter aus dem Cluster
make component-delete
```

```bash
# Löscht ces-exporter aus dem Cluster und installiert es anschließend erneut
make component-reinstall
```

