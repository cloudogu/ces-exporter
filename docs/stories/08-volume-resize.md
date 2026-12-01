# Ziel-PVCs vor dem Import bei Bedarf vergrößern

> Als **Administrator eines Multinode-CES** möchte ich **die Ziel-PVCs von V2-Dogus, V3-Dogus und ausgewählten Plattform-Komponenten vor dem Datentransfer automatisch vergrößern lassen**, um **die Daten auf Ziel-Volumes mit mindestens der Kapazität der zugehörigen Quell-Volumes übertragen zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die Multinode-CES-Instanzen mit V2-Dogus, V3-Dogus oder zustandsbehafteten Plattform-Komponenten migrieren.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Der Importer kann heute im bisherigen V2-Pfad die konfigurierte Mindestgröße des Daten-Volumes eines Dogus anheben und auf die Kapazität des Ziel-PVCs warten. Bei V3-Dogus und Komponenten kann ein Eigentümer mehrere PVCs mit unterschiedlichen Größen haben. Deshalb braucht der Importer für alle drei Ressourcengruppen einen gemeinsamen Schritt, der jedes zu übertragende PVC einzeln prüft und bei Bedarf vergrößert.

#### Was wünscht sich der Anwender?

- Der Importer führt den Resize-Schritt nach der Systemgleichheitsprüfung und vor dem Start des gemeinsamen Import-Jobs aus. Wenn die StorageClass eine Dateisystemerweiterung beim Mount verlangt, berücksichtigt der Ablauf diese Anforderung beim Anhalten der Ziel-Workloads. [Ticket 05 zur Systemgleichheit](05-systemgleichheit.md) · [Ticket 06 zum Importablauf](06-use-exporter-api.md)
- Der Schritt verwendet die für den Transfer ermittelten PVC-Paare. Für V3-Dogus und Komponenten gilt die eindeutige Zuordnung über `ownerType`, `ownerName` und PVC-Name. Bei V2-Dogus gelten die bisherigen Zuordnungs- und Ausschlussregeln. Der Abgleich wird vor der ersten Größenänderung vollständig geprüft. [Ticket 01 zur Discovery](01-discovery.md) · [Ticket 06 zur PVC-Zuordnung](06-use-exporter-api.md)
- Für jedes PVC-Paar ist die bestätigte Kapazität des Quell-PVCs die Mindestgröße im Ziel. Gleich große oder größere Ziel-PVCs bleiben unverändert. Eine ausreichend hohe, bereits laufende Größenanforderung wird weiter beobachtet. Eine vorhandene größere Anforderung wird beibehalten.
- Der Importer verwendet je nach Ressource den vorgesehenen Weg zur Erweiterung, bei V2-Dogus weiterhin über `spec.resources.minDataVolumeSize` der Dogu-CR. Der Import-Job startet erst, wenn die Ziel-PVCs die erforderliche Kapazität erreicht haben und eine eventuell erforderliche Dateisystemerweiterung abgeschlossen ist.
- Fehlende oder mehrdeutige Zuordnungen, fehlende Kapazitätsdaten, abgelehnte oder nicht unterstützte Erweiterungen und Zeitüberschreitungen brechen die Migration vor dem Start des Import-Jobs ab. Die Meldung nennt Eigentümer, betroffenes PVC, verfügbare Kapazität, benötigte Mindestgröße und den Fehlergrund, soweit bekannt. Ein erneuter Lauf berücksichtigt bereits abgeschlossene oder laufende Erweiterungen.

#### Was soll getan werden?

- [ ] Die bestätigte Quellkapazität für jedes migrationsrelevante PVC in den bestehenden Quellinventaren bereitstellen. Für V3-Dogus und Komponenten den PVC-Vertrag von `GET /v3/export/{ownerType}/{ownerName}` ergänzen und in OpenAPI dokumentieren. Die V2-Kapazität über den bestehenden V2-Pfad bereitstellen. [Ticket 03 zur Exporter-API](03-Exporter-API.md)
- [ ] Den bisherigen Resize-Aufruf durch einen gemeinsamen Importer-Schritt für V2-Dogus, V3-Dogus und Komponenten ersetzen. Die Transferzuordnung wiederverwenden, vor Änderungen vollständig prüfen und den Größenbedarf je Ziel-PVC berechnen.
- [ ] Größenänderungen über die für das Ziel vorgesehene Ressource anfordern und die nötigen Kubernetes-Berechtigungen ergänzen. Auf die bestätigte Kapazität und den Abschluss der Dateisystemerweiterung warten. Die Wartezeit begrenzen und einen Abbruch des Migrationslaufs berücksichtigen.
- [ ] Den Resize-Schritt für Testmigration und finale Migration in den Ablauf einbinden. Bei einem Fehler den vorhandenen Ablauf zur Wiederherstellung des Zielbetriebs verwenden.

#### Was soll explizit nicht getan werden?

- Quell-PVCs ändern, Ziel-PVCs verkleinern, neu anlegen oder ersetzen oder die StorageClass wechseln.
- Discovery, Systemgleichheitsprüfung, Mount-Erzeugung oder rsync-Transfer in diesem Ticket implementieren. [Ticket 04 zu den Import-Job-Mounts](04-importer-volumes.md)

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)

## Akzeptanzkriterien

- [ ] In einem gemischten System durchlaufen ein V2-Dogu, ein V3-Dogu mit mehreren PVCs und eine ausgewählte Komponente denselben Resize-Schritt. Nur zu kleine Ziel-PVCs werden erweitert. Gleich große und größere Ziel-PVCs bleiben unverändert. 
- [ ] Eine bereits laufende Erweiterung mit ausreichender Zielgröße löst bei einem erneuten Lauf keine weitere Größenänderung aus. Eine größere bestehende Anforderung wird beibehalten. Der Import-Job startet in beiden Fällen erst nach bestätigter Zielkapazität und abgeschlossener Dateisystemerweiterung.
- [ ] Bei einem fehlenden oder mehrdeutig zugeordneten PVC oder fehlender Quellkapazität wird kein Resize angefordert. Bei einer abgelehnten, nicht unterstützten oder nicht rechtzeitig abgeschlossenen Erweiterung startet kein Import-Job. Die Fehlermeldung enthält den betroffenen Claim und den Grund.