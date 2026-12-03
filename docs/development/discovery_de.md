# Discovery für die CES-Migration

Bei einer Migration müssen die Daten aus dem Quellcluster auf den passenden Speicher im Zielcluster gelangen. Die Discovery beantwortet dafür zwei Fragen. Welche Speicher gehören zu den ausgewählten Dogus und Komponenten? Welche davon verwendet ein bestimmter Pod?

In Kubernetes verweist ein Pod über einen PersistentVolumeClaim (PVC) auf seinen dauerhaften Speicher. Die Discovery liest die Ressourcen im Cluster und stellt die Zuordnung als Inventar bereit. Die Datenübertragung übernimmt später die Migration.

## Wie das Inventar entsteht

Für V3-Dogus und Komponenten folgt die Discovery der Kette **Dogu oder Komponente → Workload → PVC**. Ein Workload wie ein Deployment oder StatefulSet beschreibt, welche Pods laufen sollen und welche PVCs sie verwenden. Die Discovery liest diese Beschreibung und findet vorhandene PVCs auch dann, wenn der Workload auf null Pods skaliert ist. Bei V2 startet die Suche direkt bei den PVCs.

### Dogu V2

Wie der bisherige Importer sucht die Discovery nach PVCs mit dem Label `dogu.name`. Ein solcher V2-PVC erscheint auch ohne Workload im Inventar. Die Discovery ergänzt gefundene Workloads und Pods. Der Name der Dogu-CR hat Vorrang, falls eine passende CR vorhanden ist. Eine Dogu-CR ist das Kubernetes-Objekt, mit dem der Dogu-Operator einen Dogu verwaltet. Weist die CR den Dogu als V3 aus, gilt der V3-Pfad.

### Dogu V3

Hier beginnt die Suche bei einem Dogu-Objekt mit `spec.doguApiVersion: v3`. Das Label `k8s.cloudogu.com/dogu.name` verbindet es mit seinen Workloads. Nexus kann zum Beispiel ein StatefulSet für die Anwendung und eines für PostgreSQL haben. Beide gehören im Inventar zu derselben Dogu-CR.

Ein eigenständiger PVC muss im installierten Helm-Release angelegt sein. Bei einem StatefulSet zeigt die PVC-Vorlage im Workload, welche Claims Kubernetes für seine Replikate erzeugt.

### Komponenten

Das Label `k8s.cloudogu.com/stateful-component: "true"` am Component-Objekt gibt die Komponente für die Migration frei. Ein zugehöriger PVC kommt in das Inventar, wenn er außerdem das Label `k8s.cloudogu.com/backup-scope` trägt. Die Zuordnung läuft über den Workload und lässt sich über das Helm-Release oder die PVC-Vorlage eines StatefulSets belegen. So kann die Discovery zum Beispiel das LDAP-Volume von LOP-IdP auch dann zuordnen, wenn auf dem PVC selbst der Komponentenname fehlt.

## Wie Exporter, Webhook und Importer zusammenspielen

Die Discovery-Library stellt zwei Abfragen bereit. Die **Namespace-Abfrage** liefert das Inventar. Die **Pod-Abfrage** liefert die ausgewählten PVCs eines konkreten Pods und die Namen der Volumes in seiner Beschreibung.

Im vorgesehenen Migrationsablauf greifen die Aufgaben so ineinander.

1. Der **Export-Controller** fragt im Quellcluster das Inventar ab und erkennt daran, welche Workloads für den Export vorbereitet werden müssen.
2. Der **Admission Webhook** prüft bei der Erstellung eines Ersatz-Pods dessen Volumes. Der Exporter-Sidecar kann dadurch genau die ausgewählten PVCs einbinden und ihre Daten für den Transfer bereitstellen.
3. Der **Importer** ermittelt das Inventar der Zielseite und vergleicht es mit der Quelle. Er findet das Gegenstück anhand von Eigentümertyp, Eigentümername und PVC-Name. Danach kann er die Daten auf den passenden Ziel-PVC übertragen.

Mehrere Verwendungen desselben PVCs ergeben einen Inventareintrag mit den zugehörigen Workloads. Fehlt ein erwarteter PVC oder ist die Zuordnung widersprüchlich, bricht die Abfrage mit einem Fehler und ohne Teilergebnis ab. Ein leeres Inventar ist ein gültiges Ergebnis, wenn keine PVCs ausgewählt werden.

## Discovery direkt prüfen

Die Test-CLI nutzt bereits dieselbe Library. Sie liest über einen Kubernetes-Kontext die Ressourcen im Cluster. So lässt sich die Zuordnung auch vor der Einbindung in Exporter, Webhook und Importer prüfen.

```bash
go run ./cmd/discovery --context ces-test --namespace ecosystem --category doguv3
```

Wähle statt `ces-test` deinen Kubernetes-Kontext. Mit `--category doguv2` oder `--category component` prüfst du die anderen Pfade. Ohne Kategorie fragt die CLI alle drei ab. Mit `--pod-file pod.yaml` kannst du außerdem ein lokales Pod-Manifest prüfen, bevor der Pod im Cluster angelegt wird. Die CLI gibt die Auswahl als JSON aus.
