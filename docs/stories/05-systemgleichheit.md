# Systemgleichheit für V3-Dogus und ausgewählte Plattform-Komponenten prüfen

> Als **Administrator eines Multinode-CES** möchte ich **den Bestand und die installierten Versionen der zu migrierenden Ressourcen sowie die Soll-Replikazahl je V3-Workload vor dem Import zwischen Quell- und Zielcluster abgleichen lassen**, um **Abweichungen vor dem Anhalten der Ziel-Workloads und der Datenübertragung beheben zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die ein Multinode-CES mit V3-Dogus, ausgewählten Plattform-Komponenten oder V2-/V3-Mischbetrieb automatisch migrieren.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Der CES-Importer vergleicht heute die Dogu-Bestände und -Versionen anhand der Systeminformationen. Bei Komponenten prüft er, ob die in der Quelle installierten Komponenten im Ziel vorhanden sind und dieselbe Version haben. Die Prüfung kennt weder die Soll-Replikazahl einzelner V3-Workloads noch den beidseitigen Bestand der für die automatische Migration ausgewählten Komponenten. Bei einem V3-Dogu mit mehreren Workloads können die Replikas unterschiedlich verteilt sein, obwohl ihre Summe pro Dogu gleich ist. [ADR 0067 zur Systemgleichheit](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#erweiterung-der-überprüfung-der-systemgleichheit)

#### Was wünscht sich der Anwender?

- V3-Dogus und ausgewählte Plattform-Komponenten werden beidseitig anhand von `ownerType` und `ownerName` (Name der CR) abgeglichen. Auf beiden Seiten müssen dieselben Ressourcen in denselben installierten Versionen vorliegen. Die Auswahl der Komponenten folgt der [gemeinsamen Discovery](01-discovery.md).
- Für jeden V3-Dogu werden die zugehörigen Workloads über eine clusterübergreifend vergleichbare Identität einander zugeordnet. Fehlende oder zusätzliche Workloads und abweichende Soll-Replikazahlen je Workload führen zu einem Fehler. Die Prüfung verwendet die konfigurierte Replikazahl einschließlich des Kubernetes-Standardwerts. Vorübergehend fehlende oder nicht bereite Pods ändern diesen Wert nicht.
- Im Mischbetrieb behandelt der bisherige Dogu-spezifische Pfad der Systeminformationen, Validierung und Volume-Vergrößerung ausschließlich V2-Dogus. Bestehende V2-Dogus ohne explizite API-Version fallen weiterhin unter die V2-Standardsemantik. Die bisherigen V2-Prüfregeln und die bestehende allgemeine Komponentenprüfung bleiben erhalten.
- Die Prüfung läuft bei Test- und finaler Migration vor dem migrationsbedingten Anhalten der Ziel-Workloads. Bei Abweichungen oder nicht verlässlich abrufbaren Inventardaten bricht der Importer ab, bevor er den Import-Job startet. Die Meldung benennt die betroffene Seite, Ressource und gegebenenfalls den Workload sowie bei abweichenden Werten die Werte aus Quelle und Ziel.

#### Was soll getan werden?

- [ ] Das Quellinventar aus `GET /v2/resources` im CES-Importer verwenden und den Vertrag aus [Ticket 03](03-Exporter-API.md) für V3-Dogus um Workload-Identität und Soll-Replikazahl ergänzen und in OpenAPI dokumentieren. Den gleichen Inventarvertrag mit der gemeinsamen Discovery für das Ziel ermitteln.
- [ ] Im CES-Importer fehlende und zusätzliche V3-Dogus und ausgewählte Komponenten, unterschiedliche installierte Versionen sowie fehlende, zusätzliche oder unterschiedlich skalierte Workloads von V3-Dogus melden. Unvollständige oder mehrdeutige Daten mit Ressourcenkontext behandeln.
- [ ] Den Abgleich in die vorhandene Systemgleichheitsprüfung des automatischen Migrationsablaufs einbinden. Die Dogu-Daten für die bisherige Systeminformation, Validierung und Volume-Vergrößerung beidseitig auf V2 begrenzen und die bestehenden Prüfregeln in Regressionstests abdecken.

#### Was soll explizit nicht getan werden?

- Quell- und Ziel-PVCs zuordnen oder Ziel-PVCs für V3-Dogus und Komponenten vergrößern.
- Workloads skalieren, Ressourcen installieren oder Versionen angleichen.
- Komponenten-Replikazahlen oder einzelne Werte der Dogu-Konfiguration vergleichen. [ADR 0067 zur Dogu-Konfiguration](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#voraussetzung-für-die-übernahme-der-dogu-konfiguration)

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)

## Akzeptanzkriterien

- [ ] Ein gemischtes System mit identischem V2- und V3-Dogu-Bestand, identischen ausgewählten Komponenten, passenden installierten Versionen und übereinstimmenden Soll-Replikazahlen je V3-Workload besteht die Systemgleichheitsprüfung. Ein V2-Dogu ohne explizite API-Version wird nach den bisherigen Regeln geprüft. V3-Dogus gelangen nicht in die bisherige Volume-Vergrößerung.
- [ ] Ein nur in der Quelle oder nur im Ziel vorhandener V3-Dogu oder eine nur einseitig ausgewählte Komponente führt zum Abbruch. Abweichende installierte Versionen von V3-Dogus oder ausgewählten Komponenten führen ebenfalls zum Abbruch. Die Meldung nennt Typ, Name und die betroffene Seite bzw. beide Versionen.
- [ ] Ein nur auf einer Seite vorhandener V3-Workload führt zum Abbruch. Bei zwei übereinstimmenden Workload-Identitäten mit Soll-Replikazahlen `2/1` in der Quelle und `1/2` im Ziel schlägt die Prüfung trotz gleicher Summe fehl. Die Meldung nennt Dogu, Workload und beide Werte. Bei gleichen Sollwerten führen vorübergehende Unterschiede in der Anzahl bereiter Pods zu keiner Abweichung in der Systemgleichheitsprüfung.
- [ ] Ein fehlgeschlagener Inventarabruf oder unvollständige bzw. mehrdeutige Workload-Daten führen in der Test- und finalen Migration zum Abbruch vor dem Anhalten der Ziel-Workloads. Der Import-Job wird nicht angelegt. Ein gültiges leeres V3- und Komponenteninventar auf beiden Seiten wird akzeptiert.
