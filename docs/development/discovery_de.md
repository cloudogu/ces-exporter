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

### Technischer Ablauf

#### Inventar für einen Namespace

1. **Abfrage eingrenzen und Eigentümer lesen.** `Inventory` prüft den Namespace und die Kategorien. Ohne Kategorie berücksichtigt die Discovery V2-Dogus, V3-Dogus und Components. Sie liest nur die für die Auswahl nötigen Dogu- und Component-CRs. Bei Components prüft sie zusätzlich, ob `spec.deployNamespace` leer ist oder dem abgefragten Namespace entspricht. Als Eigentümername verwendet sie immer `metadata.name` der CR. Der Dogu-Kurzname und der Helm-Release-Name einer Komponente können beim Zuordnen als weitere Namen dienen.
2. **V2-Daten-PVCs direkt abrufen.** Für jeden V2-Dogu fragt die Discovery den PVC mit dem Namen der CR per `Get` ab. Fehlt er, bleibt der Dogu zunächst ohne PVC im Inventar. Erst wenn ein zugeordneter unterstützter Workload diesen Daten-PVC ausdrücklich referenziert, gilt er als erwartet und sein Fehlen als Fehler.
3. **Deployments und StatefulSets zuordnen.** Sobald es mindestens einen Eigentümer gibt, listet die Discovery die Deployments und StatefulSets im Namespace. Sie untersucht deren aktuelle Pod-Vorlagen und bei StatefulSets zusätzlich die `volumeClaimTemplates`. V2-Workloads lassen sich über das Label `dogu.name` am Workload oder seiner Pod-Vorlage oder über eine Referenz auf eine V2-Dogu-CR zuordnen. Für V3-Dogus und Components gelten die oben beschriebenen Label- und Helm-Regeln. Ein Workload ohne passenden Eigentümer wird übersprungen. Mehrere passende Eigentümer führen zu `ErrConflictingOwnership`.
4. **PVCs aus Referenzen und Vorlagen ermitteln.** Explizite Mounts stehen in `spec.template.spec.volumes` und nennen den PVC in `persistentVolumeClaim.claimName`. Bei V2 zählt nur der Daten-PVC. Bei V3 und Components zählt ein expliziter Mount nur, wenn der Workload per Annotation auf ein Helm-Release im selben Namespace verweist und dessen Manifest sowohl den Workload als auch den PVC enthält. Die Discovery liest dafür die passende Revision aus einem Secret. Für `volumeClaimTemplates` listet sie die PVCs einmal pro Abfrage und sucht nach Namen der Form `<vorlage>-<statefulset>-<ordinal>`. Erneute Zugriffe auf bereits geladene PVCs oder Helm-Manifeste bedient sie aus dem Speicher der laufenden Abfrage.
5. **PVCs prüfen und zusammenführen.** Die Discovery prüft vorhandene Eigentümerlabels, gegebenenfalls Helm-Annotationen und bei PVCs aus Vorlagen vorhandene StatefulSet-Referenzen einschließlich der UID. Bei Components setzt die Auswahl das Label `k8s.cloudogu.com/backup-scope` am vorhandenen PVC voraus. Erwartete fehlende PVCs, widersprüchliche Zuordnungen oder ausgewählte PVCs mit `volumeMode: Block` führen zu einem Fehler. Ein PVC hat einen Schlüssel aus Eigentümertyp, CR-Name und PVC-Name. Der Eintrag sammelt die zugehörigen Workloads mit gewünschter Replikazahl und bei PVCs aus Vorlagen mit der Replikanummer.
6. **Hinweise und beobachtete Pods ergänzen.** Die Discovery prüft auch CronJobs, DaemonSets, Jobs, eigenständige ReplicaSets und ReplicationControllers auf Hinweise zu relevanten PVCs. Jobs eines CronJobs und ReplicaSets eines Deployments überspringt sie dabei, weil der übergeordnete Controller die aktuelle Vorlage liefert. Hat mindestens ein ausgewählter PVC einen unterstützten Workload, listet die Discovery die Pods im Namespace. Sie verknüpft einen Pod mit dem PVC-Eintrag, wenn der Pod den PVC tatsächlich referenziert und seine Controller-Referenz zur UID des erfassten Workloads führt. Die fertige PVC-Liste ist nach PVC-Namen sortiert.

Beispiel für ein StatefulSet `db` mit der Vorlage `data`, Startordinal `2` und zwei gewünschten Replikaten. Der erwartete Bereich umfasst `data-db-2` und `data-db-3`. Ein vorhandener und passender `data-db-0` kann ebenfalls im Inventar stehen. Bei einem V3-Dogu führt ein fehlender `data-db-3` trotzdem zu `ErrMissingClaim`.

#### Volumes für einen einzelnen Pod

1. **Controller verfolgen.** `ResolvePod` beendet die Suche früh, wenn der Pod keine PVC-Volumes hat. Andernfalls folgt die Discovery seiner Controller-Referenz in `metadata.ownerReferences`. Ein StatefulSet wird direkt gelesen. Bei einem Deployment-Pod führt der Weg über das ReplicaSet zum Deployment. Bei einem geplanten Job folgt die Discovery dem Job bis zum CronJob, um dessen aktuelle Vorlage für die Diagnose zu prüfen. Bei jedem Schritt gleicht sie die gespeicherte UID mit dem gefundenen Objekt ab. So kann ein neu erstellter Controller mit demselben Namen nicht irrtümlich dem alten Pod zugeordnet werden. Ohne bekannte Controller-Referenz bleibt die Auswahl leer.
2. **Auswahl auf den Pod begrenzen.** Die Discovery ordnet den aktuellen Workload den ausgewählten Dogus oder Components zu und wendet dieselben PVC-Regeln an. Sie berücksichtigt dabei nur PVCs, die der Pod tatsächlich referenziert. Für `db-3` kommt aus der Vorlage `data` beispielsweise nur `data-db-3` infrage. Die anderen Ordinale des StatefulSets werden für diese Abfrage nicht geprüft.
3. **Volume-Namen ausgeben.** Für jeden ausgewählten PVC liefert die Discovery den zugehörigen Namen aus `pod.spec.volumes[].name`. Verweisen zwei Pod-Volumes auf denselben ausgewählten PVC, enthält das Ergebnis beide Volume-Namen in der Reihenfolge des Pods. Ein Hinweis auf einen nicht unterstützten Controller führt bei dieser Abfrage zu `ErrUnsupportedWorkload`.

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
