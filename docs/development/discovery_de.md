# Discovery für die CES-Migration

Bei einer Migration müssen die Daten aus dem Quellcluster auf die passenden Volumes im Zielcluster gelangen. Die Discovery beantwortet dafür zwei Fragen. Welche Volumes gehören zu den ausgewählten Dogus und Komponenten? Welche davon verwendet ein bestimmter Pod?

In Kubernetes verweist ein Pod über einen PersistentVolumeClaim (PVC) auf dauerhaften Speicher. Die Discovery liest die Ressourcen im Cluster und stellt die Zuordnung als Inventar bereit.

## Wie das Inventar entsteht

### Dogus und Komponenten auswählen

Die Discovery sucht zuerst im abgefragten Namespace nach den Dogu- und Component-Objekten (Custom Resources, kurz CRs). Ohne Kategorieauswahl berücksichtigt sie alle drei Gruppen.

- **Dogu V2** und **Dogu V3** stammen aus derselben Dogu-Liste, die einmal gelesen wird. Ist `spec.doguApiVersion` leer oder steht dort `v2`, gehört der Dogu zu V2. Steht dort `v3`, gehört er zu V3.
- **Komponenten** brauchen das Label `k8s.cloudogu.com/stateful-component: "true"`. Außerdem muss `spec.deployNamespace` leer sein oder dem abgefragten Namespace entsprechen.

Erst danach sucht die Discovery nach den PVCs. Ein ausgewählter Dogu oder eine ausgewählte Komponente kann auch ohne PVC im Inventar stehen. Als Workloads betrachtet die Discovery Deployments und StatefulSets. Sie beschreiben, welche Pods Kubernetes starten soll und welche Volumes diese Pods einbinden sollen.

### Dogu V2

Die Discovery sucht im selben Namespace direkt nach dem Daten-PVC mit dem Namen des Dogu-Objekts (`metadata.name`). Heißt der Dogu `ldap`, sucht sie nach dem PVC `ldap`.

Die Discovery erkennt die Workloads des Dogus am Label `dogu.name` am Workload oder seiner Pod-Vorlage oder an einer Referenz auf die V2-Dogu-CR. Beim PVC trägt sie die Workloads ein, deren aktuelle Pod-Vorlage den Daten-PVC nennt.

Der PVC kann auch ohne Workload im Inventar stehen. Fehlt er und verweist die aktuelle Pod-Vorlage eines zugeordneten Workloads darauf, meldet die Discovery einen Fehler.

### Dogu V3

Die Discovery liest die Liste `status.volumeStatus` aus dem Dogu-Objekt.

- `claimName` nennt den PVC. Die Discovery ruft ihn im selben Namespace ab und meldet einen Fehler, wenn er fehlt.
- `mountedBy` nennt die Workloads, die den PVC einbinden. Die Discovery liest die dort genannten Deployments und StatefulSets. Ist die Liste leer, kann der PVC trotzdem im Inventar stehen.
- `state` spielt für die Auswahl keine Rolle. Auch ein PVC, der gerade vergrößert wird, zählt.

### Komponenten

1. **Workloads finden.** Die Discovery sucht nach Deployments und StatefulSets mit dem Label `k8s.cloudogu.com/component.name`. Der Labelwert muss dem Namen des Component-Objekts (`metadata.name`) oder dessen `spec.name` entsprechen.
2. **PVCs finden.** Die Pod-Vorlage kann einen PVC direkt beim Namen nennen. Ein StatefulSet kann zusätzlich eine Vorlage für einen PVC pro Replikat haben. Aus der Vorlage `data` des StatefulSets `db` entstehen zum Beispiel `data-db-0` und `data-db-1`.
3. **PVCs auswählen.** Die Discovery übernimmt vorhandene PVCs mit dem Label `k8s.cloudogu.com/backup-scope`. Dazu gehören auch markierte PVCs früherer Replikate.

Fehlt ein direkt referenzierter PVC, überspringt die Discovery ihn. Ist eine StatefulSet-PVC-Vorlage mit `backup-scope` markiert und fehlt der PVC für ein gewünschtes Replikat, meldet die Discovery einen Fehler.

## Namespace-, Owner- und Pod-Abfrage

Die **Namespace-Abfrage** (`Inventory`) liefert die ausgewählten Dogus und Komponenten mit ihren PVCs. Mehrere Verwendungen desselben PVCs ergeben einen Inventareintrag mit den zugehörigen Workloads.

Die **Owner-Abfrage** (`InventoryForOwner`) erwartet den Namespace, den Owner-Typ (`dogu` oder `component`) und den Namen des CRs (`metadata.name`). Sie ermittelt die PVCs und Workloads dieses Owners. Fehlt der Owner oder erfüllt er die Migrationskriterien nicht, ist das Inventar leer. Ein für die Migration geeigneter Owner erscheint auch ohne PVCs im Ergebnis.

Die **Pod-Abfrage** (`ResolvePod`) liefert die ausgewählten PVCs eines konkreten Pods und ihre Volume-Namen aus `spec.volumes`. Sie berücksichtigt die aktuelle Workload-Beschreibung. Der Bibliothek kann der Pod auch übergeben werden, bevor Kubernetes ihn speichert.

Fehlt ein erwarteter PVC, ist die Zuordnung widersprüchlich oder schlägt ein erforderlicher API-Zugriff fehl, bricht die Abfrage mit einem Fehler und ohne Teilergebnis ab.

### Technischer Ablauf

#### Inventar für einen Namespace

1. **PVCs prüfen und zusammenführen.** Die Discovery prüft vorhandene Eigentümerlabels und bei PVCs aus Vorlagen die verfügbaren StatefulSet-Referenzen einschließlich der UID. Der PVC-Schlüssel besteht aus Eigentümertyp, CR-Name und PVC-Name. Der Eintrag sammelt die Workloads mit gewünschter Replikazahl und bei PVCs aus Vorlagen mit der Replikanummer.
2. **Beobachtete Pods ergänzen.** Die Discovery ordnet einen Pod zu, wenn er den PVC verwendet und zu einem der erfassten Workloads gehört. Dafür gleicht sie die UID des zuständigen Kubernetes-Controllers ab. Die fertige PVC-Liste ist nach PVC-Namen sortiert.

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

Mit `--format` wählst du JSON (Standard), YAML oder eine Tabelle (`list`). In JSON und YAML liefert die Namespace-Abfrage eine Liste von PVCs. Die Pod-Abfrage liefert ein Objekt mit `volumes` und bei ausgewählten Volumes auch `workload`. Für StatefulSets kommt `ordinal` hinzu. Die PVC-Tabelle enthält eine Zeile pro PVC und zugehörigem Workload. PVCs ohne Workload erhalten eine eigene Zeile. Die Pod-Tabelle enthält eine Zeile pro ausgewähltem Volume mit Workload und Ordinalzahl.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3 --format list
```
