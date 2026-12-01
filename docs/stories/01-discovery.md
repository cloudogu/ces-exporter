> Als **Administrator eines Multinode-CES** möchte ich **die zu migrierenden Volumes von V2- und V3-Dogus sowie Plattform-Komponenten auf beiden Clustern automatisch ermitteln lassen**, um **ihre persistenten Daten beim Wechsel auf ein anderes Multinode-CES vollständig und den richtigen Ziel-Volumes zugeordnet übertragen zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die Multinode-CES-Instanzen mit V3-Dogus, zustandsbehafteten Plattform-Komponenten oder V2-/V3-Mischbetrieb migrieren.
- Das CES-Entwicklungsteam für den Export-Controller, den Admission Webhook und die Auswahl der Ziel-PVCs im Importer.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Im CES-Exporter brauchen zwei Stellen dieselbe Zuordnungslogik. Der **Export-Controller** ermittelt, welche Workloads migrationsrelevante PVCs nutzen, und veranlasst die Ersetzung der betroffenen Pods. Der **Admission Webhook** ermittelt bei der Erstellung eines Ersatz-Pods dessen Eigentümer und die konkreten PVCs, die der Exporter-Sidecar einbinden soll. Beide müssen für denselben Workload dieselben PVCs auswählen.

Der CES-Importer bindet die passenden Ziel-PVCs in den Import-Job ein. Heute ermittelt er Dogu-PVCs über das Dogu-Label am PVC. Ein V3-Dogu kann mehrere Workloads und mehrere PVCs haben. Auch ausgewählte Plattform-Komponenten können persistente Daten halten. Für gemischte Multinode-CES-Instanzen muss die Implementierung V2-Dogus, V3-Dogus und Komponenten mit ihren jeweiligen PVCs ermitteln können.

#### Was wünscht sich der Anwender?

- Die Implementierung ermittelt lesend im angegebenen Namespace V2- und V3-Dogus, ausgewählte Komponenten und deren migrationsrelevante PVCs. 
  - Aufrufer können die Inventarisierung auf V2-Dogus, V3-Dogus oder Komponenten einschränken. 
  - V3-Dogus werden anhand von `spec.doguApiVersion: v3` erkannt. 
  - Die Workload-Zuordnung erfolgt über `k8s.cloudogu.com/dogu.name` und für Pods über ihre Controller-OwnerReferences, bei Deployments über das ReplicaSet. 
  - Mehrere Workloads dürfen derselben Dogu-CR angehören.
- Für V2-Dogus ermittelt die Implementierung die Dogu-CR und ihre PVCs nach den bestehenden V2-Konventionen, einschließlich der Zuordnung über das Dogu-Label am PVC. 
  - Sie berücksichtigt bestehende V2-Dogu-CRs ohne explizit gesetzte `spec.doguApiVersion` gemäß der V2-Standardsemantik.
- Bei Komponenten aktiviert `k8s.cloudogu.com/stateful-component: "true"` an der Component-CR die Auswahl. 
  - Für die PVC-Auswahl gilt `k8s.cloudogu.com/backup-scope`. 
    - Zu Prüfen: Bei Statefulsets steht das Label nicht unbedingt am PVC. Diese müssen allerdings trotzdem erkannt werden.
  - Für die Zuordnung zur Component-CR wird die bestehende Konvention `k8s.cloudogu.com/component.name` berücksichtigt. 
  - Das Migrationslabel an der Component-CR genügt für die Freigabe der Komponente.
  - Das Label wird nicht per Hand an die Component-CR geschrieben. Dies muss über den entsprechenden Component-Operator anhand eines Eintrags in der values.yaml der Component erfolgen.
- Für V3-Dogus und Komponenten berücksichtigt die Discovery migrationsrelevante, vom jeweiligen Release verwaltete PVCs und aus StatefulSet-Claim-Templates erzeugte PVCs. 
  - Die relevanten Informationen können aus `spec.volumeStatus` ermittelt werden
  - Andere Volume-Typen wie `emptyDir`, ConfigMaps und Secrets gehören nicht zum PVC-Inventar.
- Jeder Inventareintrag (~ PVC) ist durch `ownerType` (`dogu` oder `component`), `ownerName` (Name der CR) und PVC-Name eindeutig identifiziert. 
  - Mehrere Referenzen auf dasselbe PVC ergeben pro Eigentümer einen Inventareintrag. 
  - Zugehörige Workloads und gegebenenfalls Pod- bzw. Replika-Referenzen bleiben für die Quellseite verfügbar. 
  - Die Pod-bezogene Abfrage funktioniert auch für einen Pod aus einem Admission-Request vor dessen Speicherung.
- Die Ziel-Discovery findet vorhandene PVCs auch bei auf null skalierten Workloads. Dadurch lässt sich der spätere Abgleich anhand desselben Eigentümers und desselben PVC-Namens durchführen. Eine leere gültige Auswahl ist von fehlenden erwarteten PVCs, mehrdeutiger Zuordnung und fehlgeschlagenen Kubernetes-Abfragen unterscheidbar. 
  - Fehler enthalten den betroffenen Eigentümer, Workload oder Claim, soweit bekannt.
- Der bestehende V2-Migrationspfad behält sein Verhalten, auch um für die Classic-Multinode Migration weiterhin verwendbar zu sein. Export-Controller und Admission Webhook für den neuen Exportmodus erkennen dennoch V2- und V3-Dogus sowie ausgewählte Komponenten.

#### Was soll getan werden?

- [ ] Einen gemeinsamen Go-Implementierungs-Standort festlegen. Vorhandene Typen, Clients und Label-Konstanten aus den bereits verwendeten Dogu- und Component-Libraries prüfen. Einen Discovery-Vertrag für die Inventarisierung je Namespace und die Auflösung eines konkreten Pods definieren.
  - Als Package im Exporter, da der Importer bereits eine implizite Laufzeitabhängigkeit zum Exporter hat.
- [ ] Die wiederverwendbare V3-Discovery aus dem [PoC](https://github.com/cloudogu/ces-exporter/pull/73) herauslösen. Workload-Zuordnung, Helm-Release-Nachweis, StatefulSet-Claim-Templates und Ausschluss externer Claims übernehmen. Die CR-Identität explizit als `ownerName` liefern. Block-PVCs mit einem verständlichen Fehler melden, solange der dateibasierte Migrationspfad sie nicht unterstützt.
- [ ] Die Ermittlung von V2-Dogus und ihren PVCs ergänzen. Die Auswahl auf Basis der bestehenden Dogu-API- und PVC-Label-Konventionen umsetzen und mit der bisherigen V2-Volume-Auswahl abgleichen.
- [ ] Die Component-Discovery ergänzen. Die Label- und Eigentümerzuordnung am gerenderten Manifest einer zustandsbehafteten Komponente prüfen. Für PVCs aus Claim-Templates prüfen, wie der `backup-scope`-Marker am erzeugten PVC ankommt. Die Behandlung fehlender und widersprüchlicher Zuordnungsmerkmale dokumentieren.
- [ ] Das PVC-Inventar unabhängig von der Liste laufender Pods ermitteln. Referenzen aus Workloads und Claim-Templates mit vorhandenen PVCs abgleichen. Deduplizierung und die Zuordnung stabiler StatefulSet-Replikas prüfen. Auf der Quellseite zugehörige Pod-Referenzen separat auflösen, damit spätere Exportprüfungen fehlende Quell-Pods erkennen können.
- [ ] Automatisierte Tests für V2-/V3-Mischbetrieb mit gemeinsamer und getrennter Auswahl ergänzen.

#### Was soll explizit nicht getan werden?

- Produktiven Admission Webhook, Exportmodus, Sidecar-Injektion oder Pod-Ersetzung implementieren.
- Exporter-API, `endpointId`, SSH-Service-Umschaltung, PVC-Mounts im Import-Job, Datenübertragung oder Systemgleichheitsprüfung implementieren.
- ConfigMaps, Secrets, Dogu-Konfiguration oder Service-Accounts migrieren. Die Helm-Release-Metadaten dienen ausschließlich als Nachweis für die PVC-Zuordnung.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)

## Aktzeptanzkriterien

&#9744; In einem Namespace mit V2-Dogus, V3-Dogus und Plattform-Komponenten liefert die Implementierung die Dogu- bzw. Component-CRs und ihre migrationsrelevanten PVCs. Die Aufrufer können V2-Dogus, V3-Dogus und Komponenten einzeln auswählen. Die V2-Auswahl erfasst auch bestehende Dogu-CRs, deren API-Konvertierung `spec.doguApiVersion` auf `v2` setzt, und liefert dieselben V2-PVCs wie die bisherige Auswahl.
&#9744; Für einen V3-Dogu mit mehreren Workloads und Replikas enthält das Inventar die zugehörigen releaseverwalteten PVCs und StatefulSet-PVCs. Jeder Claim erscheint je Eigentümer genau einmal unter `ownerType`, `ownerName` und PVC-Name. Die zugehörigen Workload- und gegebenenfalls Replika-Referenzen sind abrufbar.
&#9744; Ein Komponenten-PVC wird erfasst, wenn es der Component-CR eindeutig zugeordnet ist, die CR das Migrationslabel mit dem Wert `"true"` trägt und das PVC das `backup-scope`-Label besitzt. PVCs von Komponenten ohne aktiviertes Migrationslabel sowie Komponenten-PVCs ohne `backup-scope` fehlen im Inventar.