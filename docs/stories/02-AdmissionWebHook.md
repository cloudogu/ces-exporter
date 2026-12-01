# Exportmodus per Admission Webhook für V2- und V3-Dogus sowie Plattform-Komponenten umsetzen

> Als **Administrator eines Multinode-CES** möchte ich **die zu migrierenden Volumes von V2- und V3-Dogus sowie Plattform-Komponenten im Exportmodus automatisch über SSH bereitstellen lassen**, um **ihre persistenten Daten zum vorgesehenen Migrationszeitpunkt aus dem Quellcluster übertragen zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die Multinode-CES-Instanzen mit V2-Dogus, V3-Dogus oder zustandsbehafteten Plattform-Komponenten migrieren.
- Der CES-Importer benötigt bereite Export-Sidecars als Voraussetzung für den späteren Datentransfer.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Der Export-Controller ermittelt die betroffenen Pods, und der Admission Webhook ermittelt pro Pod, welche PVCs der Exporter-Sidecar bereitstellt. Beide verwenden dafür dieselbe Discovery. Ein Wechsel des Exportmodus erfordert eine kontrollierte Pod-Ersetzung, weil reguläre Sidecars bei der Pod-Erstellung hinzugefügt werden. Bei V2-Dogus steuert heute der Dogu-Operator den Exportmodus über `spec.exportMode`.

#### Was wünscht sich der Anwender?

- Export-Controller und Mutating Admission Webhook verwenden die [gemeinsame Discovery-Library](01-discovery.md) für V2-Dogus, V3-Dogus und zur Migration ausgewählte Komponenten.
  - Der Controller ermittelt die Workloads mit migrationsrelevanten PVCs und die Pods, die ersetzt werden müssen.
  - Der Webhook ermittelt bei `CREATE` aus dem eingehenden Pod und den aktuellen Kubernetes-Ressourcen dessen Eigentümer und die einzubindenden PVCs. Die Zuordnung erfordert keinen zusätzlichen, vom Controller gepflegten Bestand.
- Für jeden V2-Dogu ist eindeutig, welcher Mechanismus den Exportmodus steuert. Bei einem über den Webhook gesteuerten Wechsel werden Sidecar und Export-Mounts genau einmal eingebunden und Pod-Ersetzungen durch den Export-Controller koordiniert. Bestehende V2-Aufrufe über `spec.exportMode` bleiben funktionsfähig. Das Entfernen der Funktionalität aus dem Dogu-Operator wird gesondert behandelt.
- Der CES-Exporter schreibt den gewünschten Modus vor der Pod-Ersetzung in eine separate ConfigMap für den Webhook. Eine zeitgesteuerte Aktivierung bleibt möglich.
  - Bei aktivem Modus ergänzt der Webhook in betroffenen Pods den Exporter-Sidecar, schreibgeschützte Mounts der ermittelten PVCs und den öffentlichen SSH-Schlüssel des Importers. Die bestehenden Anwendungsmounts und die Helm-verwalteten Workload-Templates bleiben unverändert.
  - Bei deaktiviertem Modus starten Ersatz-Pods ohne Sidecar und dessen zusätzliche Mounts. Eine Anwendungsunterbrechung durch die Pod-Ersetzung ist zulässig da der Export im Wartungsmodus erfolgt.
- Vor der ersten Pod-Ersetzung ist der TLS-Webhook samt CA-Bundle registriert und sein Service hat einen bereiten Endpunkt. Der Controller ersetzt betroffene Pods nacheinander und prüft jeweils die Bereitschaft des Ersatz-Pods.
  - Beim Aktivieren müssen Anwendung und Export-Sidecar bereit sein. Beim Deaktivieren muss die Anwendung ohne Export-Sidecar wieder bereit sein.
  - Der Moduswechsel hat einen sichtbaren Status. Fehler und Zeitüberschreitungen werden mit Ressourcenkontext gemeldet. Wiederholungen sind begrenzt.
- Der Webhook verwendet `failurePolicy: Ignore`. Bei einem Fehler in der Zuordnung oder beim Lesen des Modus darf der Pod ohne Export-Sidecar starten. Der Controller meldet den Moduswechsel in diesem Fall erst dann als erfolgreich, wenn alle erforderlichen Ersatz-Pods mit dem jeweils erwarteten Zustand bereitstehen.
- Bereits gestoppte Quell-Workloads werden nicht automatisch gestartet. Fehlt für ein benötigtes Quell-PVC ein laufender Workload, meldet der Export-Controller einen Fehler.

#### Was soll getan werden?

- [ ] Den Mutating Admission Webhook und den Export-Controller auf Basis des [PoC](https://github.com/cloudogu/ces-exporter/pull/73) in den CES-Exporter integrieren. Für Workload-Auswahl und Pod-bezogene Auflösung die versionierte [Discovery-Library](https://ecosystem.cloudogu.com/redmine/issues/65423) anbinden.
- [ ] Die Pod-bezogene Discovery und Sidecar-Injektion für V2-Dogus anbinden. Die Zuständigkeit von Export-Controller, Webhook und Dogu-Operator für V2-Moduswechsel festlegen. Doppelte Injektionen und konkurrierende Pod-Ersetzungen verhindern. - [ ] Den Webhook per Helm für Pod-`CREATE` im Exporter-Namespace registrieren. TLS-Zertifikat und CA-Injektion, Service, erforderliche Kubernetes-Berechtigungen und Netzwerkfreigaben einrichten.
- [ ] Die Mutation umsetzen. Bei aktivem Modus Sidecar, schreibgeschützte Mounts der ermittelten PVCs und den öffentlichen SSH-Schlüssel ergänzen. Die Anwendungscontainer und deren Mounts beibehalten. Fehler bei Discovery und Konfiguration sichtbar protokollieren.
- [ ] Aktivierung und Deaktivierung im Controller umsetzen. Die zeitgesteuerte Aktivierung anbinden, den Modus vor der Pod-Ersetzung setzen und vor der ersten Ersetzung die Webhook-Bereitschaft prüfen. Ersatz-Pods anhand ihrer Identität und ihres erwarteten Zustands prüfen. Bereits korrekt bereitstehende Pods bei erneuter Verarbeitung überspringen.
- [ ] Status, begrenzte Wartezeiten und Fehlerbehandlung ergänzen. Fehlende Quell-Pods, fehlgeschlagene Injektionen und nicht bereite Ersatz-Pods als Fehler ausweisen.

#### Was soll explizit nicht getan werden?

- Discovery-Regeln erneut implementieren oder Helm-verwaltete Workload-Templates für die Sidecar-Injektion umschreiben.
- Neue Exporter-API, Auswahl des SSH-Ziels über `endpointId`, Änderungen am Importer oder den vollständigen Datentransfer umsetzen.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)


## Akzeptanzkriterien

- [ ] In einem gemischten Namespace ermitteln Export-Controller und Admission Webhook über dieselbe Library für denselben V2-, V3- oder Komponenten-Pod dieselben migrationsrelevanten PVCs. Der Webhook funktioniert dabei mit einem Admission-Pod, der noch nicht gespeichert ist. Pods nicht ausgewählter Komponenten erhalten durch den Webhook keinen Export-Sidecar.
- [ ] Bei einem V2-Dogu, dessen Exportmodus über den Webhook gesteuert wird, enthält jeder betroffene Ersatz-Pod genau einen Export-Sidecar und dessen Export-Mounts. Pro Moduswechsel koordiniert ausschließlich der zuständige Controller die Pod-Ersetzung. Im bisherigen V2-Ablauf über `spec.exportMode` stellt der Dogu-Operator den Export weiterhin bereit.
- [ ] Bei zeitgesteuerter Aktivierung beginnt die Pod-Ersetzung frühestens zum eingestellten Zeitpunkt und erst, nachdem die Webhook-ConfigMap auf aktiv steht, das CA-Bundle registriert ist und der Service einen bereiten Endpunkt hat. Der nächste betroffene Pod wird erst ersetzt, wenn Anwendung und Export-Sidecar des vorherigen Ersatz-Pods bereit sind.
- [ ] In einem Clustertest mit einem V2-Dogu, einem V3-Dogu mit mehreren Workloads und einer ausgewählten Komponente ist aus jedem injizierten Sidecar je eine Testdatei pro zugehörigem PVC lesbar. Die PVC-Mounts im Sidecar sind schreibgeschützt. Ausgeschlossene PVCs fehlen im Sidecar. Die bestehenden Anwendungsmounts und die Workload-Templates sind vor und nach der Aktivierung gleich.
- [ ] Bei Deaktivierung steht die Webhook-ConfigMap vor der ersten Pod-Ersetzung auf inaktiv. Der Wechsel ist abgeschlossen, sobald alle betroffenen Anwendungen wieder ohne Export-Sidecar und dessen zusätzliche Mounts bereit sind. Eine erneute Verarbeitung desselben Sollzustands löst bei bereits korrekten Pods keine weitere Ersetzung aus.
- [ ] Kann der Webhook Modus oder Zuordnung nicht ermitteln, darf der Pod ohne Export-Sidecar starten. Bleibt bei einer Aktivierung ein benötigter Export-Sidecar aus oder wird der Ersatz-Pod nicht bereit, meldet der Controller nach Ablauf der begrenzten Wartezeit einen sichtbaren Fehler und den Exportmodus nicht als bereit.
- [ ] Ist ein Quell-Workload mit migrationsrelevantem PVC bereits gestoppt, bleibt er gestoppt. Der Controller meldet die Aktivierung mit einem Fehler für den betroffenen Workload oder das betroffene PVC.
