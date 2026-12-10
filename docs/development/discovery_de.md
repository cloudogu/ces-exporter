# Discovery für die CES-Migration

Bei einer Migration müssen die Daten aus dem Quellcluster auf den passenden Speicher im Zielcluster gelangen. Die Discovery beantwortet dafür zwei Fragen. Welche Speicher gehören zu den ausgewählten Dogus und Komponenten? Welche davon verwendet ein bestimmter Pod?

In Kubernetes verweist ein Pod über einen PersistentVolumeClaim (PVC) auf seinen dauerhaften Speicher. Die Discovery liest die Ressourcen im Cluster und stellt die Zuordnung als Inventar bereit.

## Wie das Inventar entsteht

Die Discovery beginnt bei den Dogu- und Component-CRs. Je nach Kategorie liest sie den PVC direkt, nutzt den Volume-Status oder folgt den PVC-Referenzen der zugeordneten Workloads.

### Dogu V2

Die Discovery beginnt bei der Dogu-CR, dem Kubernetes-Objekt, mit dem der Dogu-Operator einen Dogu verwaltet. Der V2-Pfad gilt, wenn `spec.doguApiVersion` den Wert `v2` hat oder leer ist. Fehlt der V3beta1-API-Endpunkt, liest die Discovery die Dogu-CRs über den V2-Endpunkt.

Der Daten-PVC muss denselben Namen wie die Dogu-CR (`metadata.name`) haben. Er erscheint auch ohne Workload im Inventar. Das Label `dogu.name` am PVC ist optional. Widersprüchliche Eigentümerlabels führen zu einem Fehler. Die Discovery ergänzt zugehörige Workloads und die dort beobachteten Pods.

### Dogu V3

Für eine Dogu-CR mit `spec.doguApiVersion: v3` bestimmt `status.volumeStatus` die Zuordnung. `claimName` nennt den PVC und `mountedBy` nennt die zugehörigen Deployments oder StatefulSets. Das Feld `state` spielt für die Auswahl keine Rolle. Ein PVC kann auch ohne Workload im Inventar stehen.

### Komponenten

Das Label `k8s.cloudogu.com/stateful-component: "true"` am Component-Objekt gibt die Komponente für die Migration frei. Ein Kubernetes-Label-Selektor findet die zugehörigen Deployments und StatefulSets über `k8s.cloudogu.com/component.name`. Der Labelwert entspricht `spec.name` oder `metadata.name` der Komponente.

Die Discovery folgt den PVC-Referenzen in der Pod-Vorlage und den Claim-Templates von StatefulSets. Ein vorhandener PVC muss das Label `k8s.cloudogu.com/backup-scope` tragen. Fehlt ein explizit referenzierter PVC, lässt sich sein Label nicht prüfen und er wird übersprungen. Bei einem markierten Claim-Template führt ein fehlender PVC für ein gewünschtes Replikat zu einem Fehler. Vorhandene markierte PVCs früherer Replikate bleiben im Inventar.

## Namespace- und Pod-Abfrage

Die **Namespace-Abfrage** (`Inventory`) liefert die ausgewählten Dogus und Komponenten mit ihren PVCs. Mehrere Verwendungen desselben PVCs ergeben einen Inventareintrag mit den zugehörigen Workloads. Auch ein Inventar ohne PVCs kann Dogus oder Komponenten enthalten.

Die **Pod-Abfrage** (`ResolvePod`) liefert die ausgewählten PVCs eines konkreten Pods und ihre Volume-Namen aus `spec.volumes`. Sie berücksichtigt die aktuelle Workload-Beschreibung. Der Bibliothek kann der Pod auch übergeben werden, bevor Kubernetes ihn speichert.

Fehlt ein erwarteter PVC, ist die Zuordnung widersprüchlich oder schlägt ein erforderlicher API-Zugriff fehl, bricht die Abfrage mit einem Fehler und ohne Teilergebnis ab. Die Discovery berücksichtigt Deployments und StatefulSets und überspringt andere Workload-Typen ohne Meldung.

### Technischer Ablauf

#### Inventar für einen Namespace

1. **Abfrage eingrenzen und Eigentümer lesen.** `Inventory` prüft den Namespace und die Kategorien. Ohne Kategorie berücksichtigt die Discovery V2-Dogus, V3-Dogus und Komponenten. Bei Komponenten prüft sie zusätzlich, ob `spec.deployNamespace` leer ist oder dem abgefragten Namespace entspricht.
2. **Workloads und PVCs lesen.** Bei V2 ordnet die Discovery Workloads anhand des Labels `dogu.name` oder einer Referenz auf die Dogu-CR dem direkt gelesenen Daten-PVC zu. Bei V3 liest sie die in `volumeStatus` benannten Ressourcen. Bei Komponenten nutzt sie den Workload-Selektor und sucht für Claim-Templates nach PVC-Namen der Form `<vorlage>-<statefulset>-<ordinal>`.
3. **PVCs prüfen und zusammenführen.** Die Discovery prüft vorhandene Eigentümerlabels und bei Claims aus Vorlagen die verfügbaren StatefulSet-Referenzen einschließlich der UID. Der PVC-Schlüssel besteht aus Eigentümertyp, CR-Name und PVC-Name. Der Eintrag sammelt die Workloads mit gewünschter Replikazahl und bei PVCs aus Vorlagen mit der Replikanummer.
4. **Beobachtete Pods ergänzen.** Ein Pod wird zugeordnet, wenn er den PVC referenziert und seine Controller-Referenz zur UID des erfassten Workloads führt. Die fertige PVC-Liste ist nach PVC-Namen sortiert.

#### Volumes für einen einzelnen Pod

1. **Controller verfolgen.** `ResolvePod` beendet die Suche früh, wenn der Pod keine PVC-Volumes hat. Andernfalls folgt die Discovery seiner Controller-Referenz in `metadata.ownerReferences`. Ein StatefulSet wird direkt gelesen. Bei einem Deployment-Pod führt der Weg über das ReplicaSet zum Deployment. Bei jedem Schritt gleicht die Discovery die gespeicherte UID mit dem gefundenen Objekt ab, um Verwechslungen mit einem neu erstellten Controller gleichen Namens zu verhindern. Bei einem anderen Controller-Typ oder einem eigenständigen ReplicaSet bleibt die Auswahl leer.
2. **Auswahl auf den Pod begrenzen.** Die Discovery berücksichtigt nur PVCs, die der Pod tatsächlich referenziert. Bei V3 muss der PVC in `volumeStatus` stehen und `mountedBy` den aktuellen Workload nennen. Bei einer Komponente mit StatefulSet prüft die Discovery aus der Claim-Vorlage nur den PVC für das Ordinal des Pods.
3. **Volume-Namen ausgeben.** Für jeden ausgewählten PVC liefert die Discovery den zugehörigen Namen aus `pod.spec.volumes[].name`. Verweisen zwei Pod-Volumes auf denselben ausgewählten PVC, enthält das Ergebnis beide Volume-Namen in der Reihenfolge des Pods.

## Discovery direkt prüfen

Die CLI nutzt dieselbe Bibliothek und liest die Ressourcen im Cluster über einen Kubernetes-Kontext.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3
```

Wähle statt `ces-test` deinen Kubernetes-Kontext. Mit `--category doguv2` oder `--category component` prüfst du die anderen Pfade. Du kannst `--category` mehrfach angeben. Ohne Kategorie fragt die CLI alle drei ab.

Mit `--pod <name>` fragst du die Volumes eines vorhandenen Pods im Cluster ab.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --pod nexus-0
```

### Ausgabeformat

Mit `--format` wählst du das Ausgabeformat für die Namespace- und die Pod-Abfrage. Ohne Angabe oder mit `--format json` gibt die CLI ein JSON-Array aus. `--format yaml` liefert dieselben Daten als YAML-Liste. `--format list` zeigt eine lesbare Tabelle mit Spaltenüberschriften. Die PVC-Tabelle enthält eine Zeile pro PVC und zugehörigem Workload. PVCs ohne Workload erhalten eine eigene Zeile. Die Pod-Tabelle enthält eine Zeile pro ausgewähltem Volume.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3 --format list
```
