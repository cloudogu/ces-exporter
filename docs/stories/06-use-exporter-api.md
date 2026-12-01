# Exporter-API im CES-Importer für die automatische Migration nutzen

> Als **Administrator eines Multinode-CES** möchte ich **die persistenten Daten und die Konfiguration von V3-Dogus und ausgewählten Plattform-Komponenten über den CES-Importer migrieren lassen**, um **die Ressourcen im Zielcluster mit ihren Daten und Einstellungen weiterbetreiben zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die ein Multinode-CES mit V3-Dogus, ausgewählten Plattform-Komponenten oder V2-/V3-Mischbetrieb automatisch migrieren.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Der Importer fragt heute den bisherigen Exportmodus ab, wählt den SSH-Quell-Pod anhand des Dogu-Namens und synchronisiert Daten auf das zugehörige Ziel-Volume. Bei V3-Dogus und Komponenten kann ein Eigentümer mehrere Workloads, Replikas und PVCs haben. Der Importer benötigt deshalb das PVC-Inventar der Quelle und muss den gemeinsamen SSH-Service während der Migration auf den jeweils vorgesehenen Quell-Pod schalten lassen. Die neue API liefert auch die zu übernehmende Konfiguration. [ADR 0067 zur Steuerung des Imports](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#steuerung-des-imports-von-v3-ressourcen)

#### Was wünscht sich der Anwender?

- Der Importer fordert Aktivierung und Deaktivierung des neuen Exportmodus gemäß dem Migrationsablauf über die [API aus Ticket 03](03-Exporter-API.md) an und reicht einen vorgesehenen Aktivierungszeitpunkt weiter. Die Migration läuft erst weiter, wenn der Exporter `bereit` meldet. Bei einem endgültigen Fehler, einem dauerhaft ausbleibenden Bereitschaftsstatus oder einem nicht exportierbaren Quell-Workload wird die Migration mit einer nachvollziehbaren Fehlermeldung abgebrochen.
- Nach der [Systemgleichheitsprüfung aus Ticket 05](05-systemgleichheit.md) gleicht der Importer vor dem ersten Datentransfer das Quell-PVC-Inventar mit der [Zuordnung zu den Ziel-Mounts aus Ticket 04](04-importer-volumes.md) ab. Jedes migrationsrelevante PVC muss auf beiden Seiten eindeutig über `ownerType`, `ownerName` und PVC-Name zugeordnet sein. Abweichende PVC-Namen, fehlende Gegenstücke und mehrdeutige Zuordnungen führen zum Abbruch. Externe `existingClaim`-PVCs bleiben ausgeschlossen.
- Für jeden Transfer wählt der Importer den Export-Endpunkt mit `ownerType`, `ownerName` und `endpointId` aus. rsync über SSH nutzt den Quellpfad aus dem PVC-Inventar und die nach erfolgreicher Auswahl gelieferten Verbindungsdaten. Der SSH-Service wird erst nach Abschluss des laufenden Transfers auf einen anderen Endpunkt geschaltet. Im Mischbetrieb gilt dieselbe Reihenfolge auch für V2-Transfers über den gemeinsamen Service.
- Pro Ziel-PVC synchronisiert rsync den Inhalt der dort bereits vorhandenen Unterverzeichnisse aus den gleichnamigen Quellverzeichnissen. Ausgeschlossen sind `lost+found`, `_private`, Dateien direkt im Volume-Wurzelverzeichnis und ausschließlich in der Quelle vorhandene Unterverzeichnisse. Die benötigten Ziel-Unterverzeichnisse müssen vor dem Import existieren.
- Über `GET /v2/configuration/{ownerType}/{ownerName}` werden die zugehörigen ConfigMaps und Secrets sowie für V3-Dogus `spec.values` und `spec.mappedValues` abgefragt. Für ausgewählte Komponenten gilt der `backup-scope`-Filter gemäß ADR 0067. Der Importer legt ConfigMaps und Secrets im Ziel an oder überschreibt dort gleichnamige Objekte desselben Typs. Vom Service-Account-Operator erzeugte Credential-Secrets sind vom Export und Import ausgenommen. Bereits vorhandene Ziel-Credentials werden auch bei einer Namenskollision geschützt. Die beiden Felder der vorhandenen V3-Dogu-CR werden vollständig durch die Quellwerte ersetzt, einschließlich des Entfernens zusätzlicher Zielwerte.
- Der Ablauf hält betroffene Ziel-Workloads vor dem Import an und stellt nach dem Lauf ihre vorherigen Betriebszustände wieder her, auch nach Fehlern. Ziel-Blueprints werden während der Migration über `spec.stopped` pausiert. Nach dem Import von Producer-Daten gleicht der Service-Account-Operator die Accounts mit den vorhandenen Ziel-Credentials ab. [ADR 0067 zur Migration von Systemkomponenten](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#migration-von-systemkomponenten) · [ADR 0066 zum Credential-Abgleich](../../../k8s-ecosystem-architecture/adrs/0066-backup-und-restore-einzelner-dogus.md#service-accounts-bei-restores)
- V2-Dogus verwenden weiterhin den bisherigen Migrationspfad. Die bisherige Übertragung globaler Konfiguration und der Backup-Schedules bleibt erhalten.

#### Was soll getan werden?

- [ ] Die Exportmodus- und PVC-Aufrufe der neuen Exporter-API in die bestehenden Importer-Einstiegspunkte einbinden. Statusabfrage, Zeitlimits, Abbruch und Abschluss des Exportmodus im Migrationsablauf berücksichtigen.
- [ ] Aus dem abgeglichenen PVC-Inventar die Zuordnung zu Endpunkt, Quellpfad und Ziel-Mount für den gemeinsamen Import-Job bilden. Die vorhandene rsync-Logik für den sequenziellen Transfer nutzen und Fehler mit Eigentümer, PVC und gegebenenfalls Endpunkt melden.
- [ ] Die in Ticket 03 ausgesparte Konfigurationsroute im Exporter implementieren und in OpenAPI dokumentieren. Die Ressourcen anhand der Eigentümerzuordnung und der ADR-Auswahlregeln ermitteln und Credential-Secrets vor der Ausgabe ausschließen. Die Route im Importer anbinden, Ziel-Credentials beim Schreiben schützen und Secret-Inhalte aus Logs und Fehlermeldungen fernhalten.
- [ ] Die Lebenszyklussteuerung für ausgewählte Ziel-Komponenten in den bestehenden Ablauf einbinden und den Credential-Abgleich nach dem Import der Producer-Daten ausführen lassen. Fehler bei Transfer, Konfigurationsimport oder Wiederherstellung des Zielbetriebs als fehlgeschlagene Migration melden.
- [ ] Den vollständigen Ablauf für V2-/V3-Mischbetrieb mit einer ausgewählten zustandsbehafteten Komponente im Cluster prüfen. Fehler bei nicht bereitem Export, nicht zuordenbaren PVCs, Endpunktwahl und Transfer automatisiert abdecken.

#### Was soll explizit nicht getan werden?

- Discovery, Systemgleichheitsprüfung oder PVC-Mounts erneut implementieren. PVCs automatisch umbenennen oder Quell- und Zielpfade aus einer zusätzlichen Liste in der Exporter-API ableiten.
- Component-CRs, Service-Accounts, `ServiceAccountRequest`- oder `ServiceAccountProducer`-CRs sowie andere Felder der V3-Dogu-CR migrieren. Konfigurationswerte automatisch an den Zielcluster anpassen.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)

## Akzeptanzkriterien

- [ ] Bei geplanter Aktivierung startet der Importer den Transfer erst, wenn die API `bereit` meldet. Ein Fehlerstatus oder Zeitlimit führt zum Abbruch ohne Datentransfer. Wenn der Migrationsablauf den Exportmodus beendet, verwendet der Importer dafür die neue API.
- [ ] Ein gemeinsamer Import-Job überträgt die Daten mehrerer PVCs eines V3-Dogus mit mehreren Export-Endpunkten und einer ausgewählten Komponente auf die jeweils vorgesehenen Ziel-PVCs. Die Transfers verwenden den gemeinsamen SSH-Service nacheinander. Ein parallel vorhandener V2-Dogu wird weiterhin über die bisherige API migriert. Die globale Konfiguration und die Backup-Schedules werden wie bisher übertragen.
- [ ] Ein fehlendes, zusätzliches oder mehrdeutig zugeordnetes migrationsrelevantes PVC führt vor dem ersten rsync-Aufruf zum Abbruch. Schlägt die Auswahl eines Endpunkts fehl, startet kein rsync für den betroffenen Transfer. Externe `existingClaim`-PVCs, die ausgeschlossenen Verzeichnisse und Dateien im Volume-Wurzelverzeichnis werden nicht übertragen.
- [ ] Der Konfigurationsimport legt fehlende ConfigMaps und Secrets an und überschreibt vorhandene gleichnamige Objekte. In der Ziel-Dogu-CR entsprechen `spec.values` und `spec.mappedValues` vollständig der Quelle. Vom Service-Account-Operator erzeugte Credential-Secrets fehlen in der API-Antwort, und die Ziel-Credentials bleiben auch bei einer Namenskollision erhalten.
- [ ] Ein Clustertest weist nach, dass zuvor laufende Komponenten-Workloads nach dem Import wieder laufen und zuvor gestoppte gestoppt bleiben. Nach einem provozierten Transferfehler meldet der Importer die Migration als fehlgeschlagen und stellt den vorherigen Betriebszustand wieder her. Nach erfolgreichem Import von Producer-Daten funktioniert die Anmeldung mit den bestehenden Ziel-Credentials.
