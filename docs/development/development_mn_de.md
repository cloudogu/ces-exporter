# CES-Exporter für Multinode CES
Der `ces-exporter` für Multinode CES ist eine CES-Komponente, die die Daten der Multinode CES-Instanz für die Migration in eine andere Multinode CES-Instanz bereitstellt.

## Ablauf der Migration
Der grundlegende Ablauf der Migration von einer Multinode CES-Instanz in eine andere Multinode CES-Instanz ist im folgenden Diagram beschrieben:
[Migration CES MN -> CES MN](https://docs.cloudogu.com/en/ecosystem/development-manual/core-function/automatic-migration/reference/migration_flow#migration-ces-mn---ces-mn)

## API des CES-Exporters
Die API des `ces-exporter` ist in der folgenden OpenAPI-Spezifikation beschrieben: [openapi.yaml](./openapi.yaml) 

### Zweite API-Generation (`/v2`)
Die Routen unter `/v2` gibt es nur auf Multinode-Instanzen. Auf Classic antworten sie mit 404. Sie verlangen denselben API-Key wie die übrigen Routen. Sie decken V2-Dogus, V3-Dogus und für die Migration markierte Komponenten ab. Die Daten stammen aus der [PVC-Discovery](./discovery_de.md), die Sidecars aus dem [Admission Webhook](./admission-webhook_de.md).

- **Inventar:** `GET /v2/resources` listet alle Dogus und Komponenten mit Kategorie und Version. `GET /v2/export/{ownerType}/{ownerName}` listet die migrationsrelevanten PVCs eines Eigentümers mit dem Export-Endpunkt und dem Pfad im Sidecar (`/export/<pvcName>`).
- **Status:** `GET /v2/export/mode` meldet `active` erst, wenn der Exportmodus in der Webhook-ConfigMap aktiv ist und alle Export-Pods mit injiziertem Sidecar `Ready` sind. Sonst meldet sie `inactive` und nennt den ersten Grund.
- **Endpunkt-ID:** Ein Export-Endpunkt ist der Quell-Pod, der einen oder mehrere PVCs exportiert. Die ID wird bei jeder Anfrage aus dem Workload berechnet: `deployment.<name>` für alle Replikas eines Deployments, `statefulset.<name>.<ordinal>` für eine StatefulSet-Replika. Ist sie länger als 63 Zeichen, wird sie mit einem Hash gekürzt. Der Webhook setzt dieselbe ID als Label `k8s.cloudogu.com/exporter-endpoint` an den injizierten Pod.
- **Label-Umschaltung:** `POST /v2/export/{ownerType}/{ownerName}/{endpointId}` ersetzt den kompletten Selector des Services `ces-exporter-dogu-exporter` durch `k8s.cloudogu.com/exporter-endpoint: <endpointId>`. Das geschieht per Server-Side Apply (Field-Manager `ces-exporter`, mit `force`). Gleichzeitige Umschaltungen geraten deshalb nicht in einen Versionskonflikt. Die Services der Dogus und Komponenten bleiben unverändert. Mehrere Endpunkte eines Eigentümers werden nacheinander geschaltet. Es gibt keine Sperre gegen parallele Aufrufe, der letzte gewinnt.
- **Prüfung:** Erst nach erfolgreicher Prüfung liefert die Umschaltung den Exporter-Port. Der Webhook gibt jedem Sidecar seine Endpunkt-ID als `DOGU_NAME` mit, und das Sidecar-Image hängt diesen Wert an den SSH-Banner an. Die Umschaltung liest den Banner über das interne Gateway, bis sein letztes Wort exakt der angefragten ID entspricht: zum ersten Mal nach 100 ms, danach in sich verdoppelnden Abständen bis höchstens 1 s. Direkt nach dem Umschalten kann noch der vorherige Sidecar antworten. Weil der Banner zeigt, wer über den tatsächlichen Pfad antwortet, sind damit Identität und Bereitschaft nachgewiesen. Insgesamt wartet sie höchstens 10 s, so lange wie die Sidecar-Wartelogik der ersten API-Generation. Antwortet in dieser Zeit nicht der richtige Sidecar, antwortet die Route mit 503.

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

