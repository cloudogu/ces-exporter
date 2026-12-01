# Ermittelte Ziel-PVCs im Import-Job mounten

> Als **Administrator eines Multinode-CES** möchte ich **alle für die Migration ermittelten Ziel-PVCs von V2- und V3-Dogus sowie Plattform-Komponenten automatisch in den Import-Job einbinden lassen**, um **die Daten auf die jeweils vorgesehenen Volumes im Zielcluster übertragen zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die ein Multinode-CES mit V2-Dogus, V3-Dogus oder zustandsbehafteten Plattform-Komponenten migrieren.
- Der CES-Importer benötigt für den späteren Datentransfer einen eindeutig zugeordneten, beschreibbaren Zielpfad je PVC.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Der CES-Importer ermittelt heute Ziel-PVCs anhand des Dogu-Labels und leitet den Volume-Namen und den Mount-Pfad aus dem Dogu-Namen ab. Das funktioniert für den bisherigen V2-Ablauf mit einem Daten-PVC pro Dogu. Bei mehreren PVCs desselben Eigentümers entstehen Kollisionen. Plattform-Komponenten werden über die bisherige Dogu-Auswahl nicht erfasst. Der gemeinsame Import-Job soll alle von der Discovery ausgewählten Ziel-PVCs mit eindeutigen Namen und Pfaden einbinden. [ADR 0067](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#steuerung-des-imports-von-v3-ressourcen)

#### Was wünscht sich der Anwender?

- Der CES-Importer nutzt die gemeinsame Discovery im Ziel-Namespace. Alle dabei für die Migration ermittelten PVCs von V2-Dogus, V3-Dogus und ausgewählten Komponenten werden im bestehenden gemeinsamen Import-Job eingebunden. Die Auswahl funktioniert auch bei gestoppten Ziel-Workloads. [DoguV3-aM: Discovery für Volumes von V3-Dogus und Komponenten in eine Library auslagern](https://ecosystem.cloudogu.com/redmine/issues/65423)
- Jedes ermittelte PVC ist im Import-Container genau einmal beschreibbar eingebunden. Ausgeschlossene Claims wie externe `existingClaim`-PVCs fehlen in den Mounts.
- Die Kubernetes-Volume-Namen und Mount-Pfade sind gültig, eindeutig und bei wiederholter Job-Erzeugung für dasselbe Inventar stabil. Das gilt auch bei mehreren PVCs pro Eigentümer, gleichen Eigentümernamen für Dogu und Komponente sowie gegenüber bestehenden Job-Mounts für Konfiguration, SSH-Schlüssel und TLS-Zertifikate.
- Der spätere Transfer kann den Zielpfad eindeutig anhand von `ownerType`, `ownerName` und PVC-Name bestimmen. Die bisherigen V2-Mount-Pfade bleiben für den bestehenden Transfer verwendbar.
- Kann die Discovery nicht abgeschlossen oder ein Mount nicht eindeutig erzeugt werden, bricht die Job-Erstellung mit einem Fehler ab. Der Fehler benennt den betroffenen Eigentümer oder Claim, soweit bekannt.
- Alle zu migrierenden Ziel-Volumes müssen gemäß ADR 0067 in derselben Zone liegen. Betroffene Komponenten-Workloads müssen vor dem Import angehalten sein. [ADR 0067 zum gemeinsamen Import-Job](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#voraussetzung-für-den-gemeinsamen-import-job) · [ADR 0067 zur Migration von Systemkomponenten](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#migration-von-systemkomponenten)

#### Was soll getan werden?

- [ ] Die versionierte Discovery-Library an die bestehende Job-Erzeugung des CES-Importers anbinden und die erforderlichen Leseberechtigungen im Ziel-Namespace ergänzen.
- [ ] Aus dem Discovery-Inventar je PVC ein Kubernetes-Volume mit dem korrekten `claimName` und einen beschreibbaren Mount im Import-Container erzeugen. Bestehende Job-Mounts und die Kompatibilität der bisherigen V2-Mount-Pfade berücksichtigen.
- [ ] Stabile Volume-Namen und Zielpfade für V3-Dogus und Komponenten festlegen. Die Zuordnung von `ownerType`, `ownerName` und PVC-Name zum Zielpfad für den späteren Transfer dokumentieren. Ungültige und mehrdeutige Zuordnungen vor der Job-Erstellung melden.
- [ ] Die Job-Erzeugung automatisiert mit V2- und V3-Dogus, mehreren PVCs eines Eigentümers, einer ausgewählten Komponente, ausgeschlossenen Claims und Discovery-Fehlern prüfen. In einem Clustertest die beschreibbaren Mounts bei gestoppten Ziel-Workloads nachweisen.

#### Was soll explizit nicht getan werden?

- Discovery-Regeln erneut implementieren, PVCs anlegen oder vergrößern oder die Systemgleichheitsprüfung ändern.
- Quell-PVCs abfragen oder zuordnen, die Exporter-API bedienen oder rsync- und Verzeichnisregeln ändern.
- Das Anhalten und Wiederherstellen der Ziel-Workloads oder eine Verteilung des Imports auf mehrere Jobs oder Zonen implementieren.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)


## Akzeptanzkriterien

- [ ] In einem Ziel-Namespace mit V2- und V3-Dogus sowie ausgewählten Komponenten enthält ein gemeinsamer Import-Job für jedes von der Discovery gelieferte PVC genau ein `Volume` und genau einen `VolumeMount` im Import-Container. Jedes Volume referenziert den vorgesehenen `claimName`. Ausgeschlossene Claims werden nicht gemountet.
- [ ] Mehrere PVCs desselben Eigentümers und gleiche Eigentümernamen für Dogu und Komponente erzeugen unterschiedliche Volume-Namen und Mount-Pfade. Bei einer erneuten Job-Erzeugung für dasselbe Inventar ergibt sich dieselbe Zuordnung. Die V2-Daten-PVCs bleiben unter ihren bisherigen Pfaden erreichbar.
- [ ] Im Clustertest mit gestoppten Ziel-Workloads und Ziel-PVCs in derselben Zone startet der Import-Job mit allen vorgesehenen Mounts. Eine Testdatei lässt sich an jedem Zielpfad schreiben und dem vorgesehenen PVC zuordnen.
- [ ] Scheitert die Discovery oder ist die Zuordnung zu einem eindeutigen Mount nicht möglich, wird kein Import-Job angelegt. Der Fehler enthält den bekannten Ressourcenkontext.
