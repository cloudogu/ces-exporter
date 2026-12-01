# Exporter-API für Exportmodus und Auswahl des aktuellen Exports bereitstellen

> Als **Administrator eines Multinode-CES** möchte ich **den Export im Quellcluster über die Exporter-API vorbereiten, seinen Status abrufen und den aktuellen Export-Endpunkt auswählen lassen**, um **die Volumendaten zum vorgesehenen Zeitpunkt automatisiert aus dem richtigen Quell-Pod übertragen zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die eine automatische Migration zwischen zwei Multinode-CES-Instanzen durchführen.
- Der CES-Importer benötigt einen stabilen API-Vertrag, um in einer späteren Story den Exportmodus abzufragen und die SSH-Quelle für den jeweiligen Transfer auszuwählen.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Die bestehende Exporter-API liefert den Status des bisherigen Exportmodus und wählt das SSH-Ziel anhand des Dogu-Namens aus. Bei mehreren Workloads, Replikas und PVCs pro Eigentümer kann ein Dogu-Name allein den benötigten Quell-Pod nicht eindeutig bezeichnen. Der [Export-Controller aus Ticket 02](02-AdmissionWebHook.md) stellt die Sidecars bereit. Die API macht den Moduswechsel steuerbar und liefert zu jedem migrationsrelevanten PVC die Informationen für die spätere Übertragung. [Bestehende API](../development/openapi.yaml) · [ADR 0067](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md)

#### Was wünscht sich der Anwender?

- Die API verwendet den Präfix `/v2` für die zweite Generation der Exporter-API. Die bestehenden Endpunkte ohne Präfix und ihr Verhalten bleiben verfügbar.
- Die API übergibt den gewünschten Exportmodus und einen optionalen Aktivierungszeitpunkt an den Export-Controller. Der Controller übernimmt Zeitsteuerung, Pod-Ersetzung und Bereitschaftsprüfung. Eine wiederholte Anfrage mit demselben Sollzustand löst keinen weiteren Moduswechsel aus.
- Der Status unterscheidet zwischen inaktiv, geplant, in Bearbeitung, bereit und fehlgeschlagen. `bereit` bedeutet, dass alle benötigten Anwendungen und Export-Sidecars bereit sind. Nach der Deaktivierung meldet der Controller `inaktiv`, sobald die betroffenen Anwendungen ohne Export-Sidecars wieder bereit sind. Fehlermeldungen benennen die betroffene Ressource, sofern sie bekannt ist.
- Das Ressourcen- und PVC-Inventar verwendet die [gemeinsame Discovery-Library](01-discovery.md). Der öffentliche Vertrag nach ADR 0067 umfasst V3-Dogus und ausgewählte Plattform-Komponenten. Welche V2-Dogus der Webhook intern bedienen darf, bestimmt die Zuständigkeitsregel aus Ticket 02. Eine Erweiterung des öffentlichen `/v2`-Inventars auf V2-Dogus erfordert einen Abgleich mit ADR 0067.
- PVC-Einträge enthalten `ownerType` (`dogu` oder `component`), `ownerName` (Name der CR), PVC-Name, Workload, gegebenenfalls die Replika-Identität, `endpointId` und den Quellpfad im Sidecar. Mehrere PVCs können denselben Export-Endpunkt nutzen. Ein mehrfach referenziertes PVC erscheint pro Eigentümer einmal.
- Der CES-Exporter schaltet den gemeinsamen SSH-Service auf den eindeutig aufgelösten Quell-Pod. Die API liefert dessen Verbindungsinformationen erst, wenn Identität und Bereitschaft des ausgewählten Ziels bestätigt sind. Ungültige, veraltete oder einem anderen Eigentümer zugehörige Endpunkte dürfen nicht als erfolgreich ausgewählt gemeldet werden.

| Methode | Endpunkt | Verhalten |
|---|---|---|
| `PUT` | `/v2/export/mode` | Aktivierung oder Deaktivierung anfordern. Bei Aktivierung ist ein optionaler Zeitpunkt möglich. Eine angenommene Anfrage meldet die Annahme des Sollzustands. |
| `GET` | `/v2/export/mode` | Sollzustand, aktuellen Fortschritt und gegebenenfalls Fehler des Moduswechsels abfragen. |
| `GET` | `/v2/resources` | V3-Dogus und ausgewählte Komponenten mit `ownerType`, `ownerName` und Version auflisten. |
| `GET` | `/v2/export/{ownerType}/{ownerName}` | Die migrationsrelevanten PVCs des Eigentümers mit ihrem jeweiligen Export-Endpunkt auflisten. |
| `POST` | `/v2/export/{ownerType}/{ownerName}/{endpointId}` | Den gemeinsamen SSH-Service auf den ausgewählten Quell-Pod schalten und nach Bereitschaftsprüfung die Verbindungsinformationen liefern. |

Die beiden `/v2/export/mode`-Routen sind ein Vertragsvorschlag für die in ADR 0067 beschriebene Steuerung des Exportmodus. Die übrigen Routen entsprechen der Endpunkttabelle des ADR. [ADR 0067](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md)

#### Was soll getan werden?

- [ ] Den Vertrag für die Modus-Endpunkte festlegen. Request, Antwort, Zeitformat, Statuswerte und Fehlerantworten in OpenAPI dokumentieren. Die vorgesehenen Routen mit ADR 0067 und dem Export-Controller aus Ticket 02 abgleichen.
- [ ] Die API-Routen mit der bestehenden Authentifizierung registrieren. Sollzustand und Aktivierungszeitpunkt an den Controller anbinden. Wiederholte Requests und die Deaktivierung eines geplanten Exports abdecken.
- [ ] Das Ressourcen- und PVC-Inventar an die Discovery-Library anbinden. Die eindeutige Zuordnung von PVCs zu Endpunkten und eine stabile Identität je Quell-Workload und Replika für den laufenden Export definieren. Mehrdeutige oder fehlende Zuordnungen als Fehler behandeln.
- [ ] Das Setzen des aktuellen Exports über `ownerType`, `ownerName` und `endpointId` implementieren. Den gemeinsamen SSH-Service gezielt umschalten und danach prüfen, ob der erwartete Quell-Pod über den Service erreichbar und bereit ist.
- [ ] Automatisierte API-Tests für Authentifizierung, Zeitsteuerung, Statuswechsel, mehrere PVCs und Replikas, falsche Eigentümerzuordnung und ein nicht bereites Ziel ergänzen. Die bestehenden API-Routen in Regressionstests abdecken.

#### Was soll explizit nicht getan werden?

- Die Konfigurationsroute `GET /v2/configuration/{ownerType}/{ownerName}` umsetzen. Das Auslesen der Konfiguration erhält ein eigenes Ticket.
- Admission Webhook, Discovery-Regeln, Importer-Aufrufe, PVC-Mounts im Import-Job oder die Datenübertragung implementieren.
- Die Kompatibilitätsregel für die V2-Sidecar-Injektion aus Ticket 02 oder den öffentlichen Geltungsbereich von `/v2` für V2-Dogus neu festlegen.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)


## Akzeptanzkriterien

- [ ] Ein authentifizierter Request kann den Exportmodus mit sofortiger oder geplanter Aktivierung anfordern. Vor dem geplanten Zeitpunkt beginnt keine Pod-Ersetzung. Eine Deaktivierung vor dem Termin hebt die geplante Aktivierung auf. Ein wiederholter Request mit demselben Sollzustand löst keinen zusätzlichen Moduswechsel aus.
- [ ] Die Statusabfrage meldet die angenommene oder laufende Aktivierung als geplant bzw. in Bearbeitung. Sie meldet `bereit` erst nach erfolgreicher Bereitschaftsprüfung aller benötigten Anwendungen und Sidecars. Nach erfolgreicher Deaktivierung meldet sie `inaktiv`. Ein Fehler des Controllers ist über die Statusabfrage sichtbar.
- [ ] `GET /v2/resources` liefert die nach ADR 0067 erfassten Ressourcen samt Typ, CR-Name und Version. Die PVC-Abfrage liefert je Eigentümer genau einen Eintrag pro migrationsrelevantem PVC. Ein Test mit mehreren Workloads, Replikas und PVCs belegt, dass verschiedene Quell-Pods unterscheidbar sind und mehrere PVCs desselben Quell-Pods denselben Export-Endpunkt referenzieren können.
- [ ] Zwei aufeinanderfolgende Auswahlanfragen für unterschiedliche Endpunkte desselben Eigentümers schalten den gemeinsamen SSH-Service jeweils auf den erwarteten Quell-Pod. Die Anfrage liefert dessen Verbindungsinformationen erst nach erfolgreicher Prüfung. Ein unbekannter, falsch zugeordneter oder nicht bereiter Endpunkt liefert einen dokumentierten Fehler.
- [ ] Die neuen Routen erfordern die bestehende API-Authentifizierung und sind in OpenAPI dokumentiert. Die bestehenden Routen ohne `/v2` behalten ihr bisheriges Verhalten.
