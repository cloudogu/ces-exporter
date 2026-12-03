# Discovery für die CES-Migration

Bei einer Migration müssen die Daten aus dem Quellcluster auf den passenden Speicher im Zielcluster gelangen. Die Discovery beantwortet dafür zwei Fragen. Welche Speicher gehören zu den ausgewählten Dogus und Komponenten? Welche davon verwendet ein bestimmter Pod?

In Kubernetes verweist ein Pod über einen PersistentVolumeClaim (PVC) auf seinen dauerhaften Speicher. Die Discovery liest die Ressourcen im Cluster und stellt die Zuordnung als Inventar bereit.

## Wie das Inventar entsteht

Für V3-Dogus und Komponenten folgt die Discovery der Kette **Dogu oder Komponente → Workload → PVC**. Ein Workload wie ein Deployment oder StatefulSet beschreibt, welche Pods laufen sollen und welche PVCs sie verwenden. Die Discovery liest diese Beschreibung und findet vorhandene PVCs auch dann, wenn der Workload auf null Pods skaliert ist. Bei V2 liest sie den Daten-PVC direkt anhand des Namens der Dogu-CR.

### Dogu V2

Die Discovery beginnt bei der Dogu-CR, dem Kubernetes-Objekt, mit dem der Dogu-Operator einen Dogu verwaltet. Der V2-Pfad gilt, wenn `spec.doguApiVersion` den Wert `v2` hat oder leer ist. Fehlt der V3beta1-API-Endpunkt, liest die Discovery die Dogu-CRs über den V2-Endpunkt.

Der Daten-PVC muss denselben Namen wie die Dogu-CR (`metadata.name`) haben. Er erscheint auch ohne Workload im Inventar. Das Label `dogu.name` am PVC ist optional. Widersprüchliche Eigentümerlabels führen zu einem Fehler. Die Discovery ergänzt zugehörige Workloads und die dort beobachteten Pods.

### Dogu V3

Hier beginnt die Suche bei einer Dogu-CR mit `spec.doguApiVersion: v3`. Das Label `k8s.cloudogu.com/dogu.name` am Workload verweist auf den Namen der CR oder den Kurznamen aus `spec.name`. Wenn beispielsweise das Anwendungs-StatefulSet und das PostgreSQL-StatefulSet von Nexus denselben Dogu referenzieren, gehören beide im Inventar zu derselben Dogu-CR.

Für einen explizit referenzierten PVC muss das Manifest der neuesten Helm-Revision mit Status `deployed` sowohl den Workload als auch den PVC deklarieren. Die Discovery findet die Revision über die Helm-Annotationen des Workloads. Bei einem StatefulSet belegt die PVC-Vorlage die Herkunft der Claims für die einzelnen Replikate. Das Inventar enthält auch vorhandene Claims früherer Replikate außerhalb des aktuell gewünschten Bereichs.

### Komponenten

Das Label `k8s.cloudogu.com/stateful-component: "true"` am Component-Objekt gibt die Komponente für die Migration frei. Die Discovery ordnet einen Workload anhand seines Labels `k8s.cloudogu.com/component.name` zu. Alternativ belegt das Helm-Release die Zuordnung, wenn sein Name dem `spec.name` der Komponente entspricht und sein Manifest den Workload enthält.

Für explizite PVC-Referenzen und StatefulSet-PVC-Vorlagen gelten dieselben Herkunftsregeln wie bei V3-Dogus. Der vorhandene PVC muss zusätzlich das Label `k8s.cloudogu.com/backup-scope` tragen. Fehlt der PVC, zeigt das Label im Helm-Manifest oder in der PVC-Vorlage an, ob er für die Migration erwartet wird. So kann die Discovery zum Beispiel das LDAP-Volume von LOP-IdP auch dann zuordnen, wenn auf dem PVC selbst der Komponentenname fehlt.

## Namespace- und Pod-Abfrage

Die **Namespace-Abfrage** (`Inventory`) liefert die ausgewählten Dogus und Komponenten, ihre PVCs und gegebenenfalls Hinweise. Mehrere Verwendungen desselben PVCs ergeben einen Inventareintrag mit den zugehörigen Workloads. Auch ein Inventar ohne PVCs kann Dogus oder Komponenten enthalten.

Die **Pod-Abfrage** (`ResolvePod`) liefert die ausgewählten PVCs eines konkreten Pods und ihre Volume-Namen aus `spec.volumes`. Sie berücksichtigt die aktuelle Workload-Beschreibung. Der Bibliothek kann der Pod auch übergeben werden, bevor Kubernetes ihn speichert.

Fehlt ein erwarteter PVC, ist die Zuordnung widersprüchlich oder schlägt ein erforderlicher API-Zugriff fehl, bricht die Abfrage mit einem Fehler und ohne Teilergebnis ab. Verwendet ein bekannter, nicht unterstützter Workload wie ein Job einen relevanten PVC, meldet die Namespace-Abfrage einen Hinweis. Bei der Abfrage eines betroffenen Pods führt dieser Befund zu `ErrUnsupportedWorkload`.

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

Die CLI gibt je nach Abfrage eine Liste der PVCs oder der Pod-Volumes aus. Standardmäßig verwendet sie JSON, mit `--prettyprint` YAML. Hinweise schreibt sie auf die Standardfehlerausgabe.
