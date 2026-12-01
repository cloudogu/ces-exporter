# Bestehende Konfiguration über die Exporter-API bereitstellen

> Als **Administrator eines Multinode-CES** möchte ich **die bestehende Konfiguration eines V3-Dogus oder einer ausgewählten Plattform-Komponente über den CES-Exporter abrufen können**, um **sie bei der automatischen Migration in das Zielsystem übernehmen zu können**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die V3-Dogus oder ausgewählte Plattform-Komponenten zwischen Multinode-CES-Instanzen migrieren.
- Der CES-Importer benötigt die Quellkonfiguration in einem dokumentierten Format, das eine Übernahme ohne Datenverlust ermöglicht. [Ticket 06 zur Nutzung der Exporter-API](06-use-exporter-api.md)

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Die bisherige Exporter-API liefert die Konfiguration für den bestehenden V2-Migrationsablauf. Für V3-Dogus und Plattform-Komponenten fehlt der in ADR 0067 vorgesehene Abruf je Eigentümer. Für die Migration werden die vorhandenen ConfigMaps und Secrets des Eigentümers sowie bei V3-Dogus die in der Dogu-CR hinterlegten Values benötigt. [ADR 0067 zur gemeinsamen Exporter-API](../../../k8s-ecosystem-architecture/adrs/0067-dogu-v3-automatische-migration.md#eine-gemeinsame-api-für-v3-dogus-und-komponenten-im-exporter)

#### Was wünscht sich der Anwender?

- `GET /v3/configuration/{ownerType}/{ownerName}` liest die bestehende Konfiguration im Quell-Namespace. `ownerType` ist `dogu` oder `component`. `ownerName` ist der Name der jeweiligen CR. Die Route verwendet die bestehende Exporter-API-Authentifizierung.
- Für einen V3-Dogu liefert die Route die ihm zugeordneten ConfigMaps und Secrets sowie ausschließlich `spec.values` und `spec.mappedValues` aus seiner Dogu-CR. Für eine ausgewählte Komponente liefert sie die zugeordneten ConfigMaps und Secrets mit dem Label `k8s.cloudogu.com/backup-scope`. Die Component-CR muss mit `k8s.cloudogu.com/part-of-automatic-migration: "true"` gekennzeichnet sein.
- Jeder Eintrag enthält Name, Ressourcenart und Inhalt. Das Antwortformat erhält Text- und Binärdaten von ConfigMaps sowie Kubernetes-Secret-Typ und Secret-Daten so, dass der Importer sie unverändert übernehmen kann.
- Die Route liefert auch die dem Eigentümer zugeordneten Credential-Secrets, die der Service-Account-Operator erzeugt und auf die `ServiceAccountRequest`-CRs verweisen. Für diese Secrets kann die Zuordnung über die referenzierende `ServiceAccountRequest`-CR erfolgen. Sie sind bei ausgewählten Komponenten auch ohne `backup-scope` zu exportieren. Secret-Inhalte erscheinen weder in Logs noch in Fehlerantworten.
- Ein gültiger Eigentümer ohne exportierbare ConfigMaps und Secrets erhält eine erfolgreiche Antwort mit leerer Ressourcenliste. Ungültige, unbekannte oder nicht für die Route vorgesehene Eigentümer liefern dokumentierte Fehlerantworten. Scheitert eine notwendige Abfrage oder lässt sich die Zugehörigkeit nicht zuverlässig bestimmen, liefert die Route einen Fehler ohne Teilergebnis.

#### Was soll getan werden?

- [ ] Die Route im CES-Exporter mit der vorhandenen Authentifizierung registrieren und Pfadparameter, Antwortschema, Datenkodierung und Fehlerantworten in OpenAPI dokumentieren.
- [ ] ConfigMaps und Secrets lesend im Quell-Namespace ermitteln, anhand der vorhandenen Eigentümerkonventionen zuordnen und die Auswahlregeln für Komponenten anwenden. Die benötigten Leseberechtigungen ergänzen.
- [ ] Die vom Service-Account-Operator erzeugten Credential-Secrets über die zugehörigen `ServiceAccountRequest`-CRs ermitteln und in die Antwort aufnehmen. Für V3-Dogus die beiden Values-Felder der Quell-CR in die Antwort aufnehmen.
- [ ] API-Tests für Authentifizierung, Ressourcenauswahl, Credential-Export, vollständige Datenübertragung und Fehlerfälle ergänzen.

#### Was soll explizit nicht getan werden?

- Konfiguration im Zielcluster schreiben oder die Route im CES-Importer anbinden.
- Globale Konfiguration, Backup-Schedules, vollständige Dogu- oder Component-CRs oder Service-Account-CRs über die neue Route ausgeben.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)

## Akzeptanzkriterien

- [ ] Ein authentifizierter Abruf für einen V3-Dogu liefert dessen zugehörige ConfigMaps und Secrets samt Name, Ressourcenart und Inhalt sowie `spec.values` und `spec.mappedValues`. Binärdaten und Secret-Typ lassen sich aus der Antwort unverändert rekonstruieren. Fremde Ressourcen und weitere CR-Felder fehlen.
- [ ] Ein Abruf für eine gekennzeichnete Komponente liefert ihre ConfigMaps und regulären Secrets mit `k8s.cloudogu.com/backup-scope` sowie die ihr zugeordneten Service-Account-Credential-Secrets. Ein gleichnamiger Dogu beeinflusst die Auswahl nicht. Eine unmarkierte Komponente und ein V2-Dogu liefern die dokumentierte Fehlerantwort für nicht unterstützte Eigentümer.
- [ ] Für beide Eigentümertypen enthält die Antwort das vom Service-Account-Operator erzeugte Credential-Secret der zugehörigen `ServiceAccountRequest`-CR mit unveränderten Daten. Das gilt auch für ein Komponenten-Credential-Secret ohne `backup-scope`. Credential-Secrets anderer Eigentümer fehlen. Bei fehlgeschlagener Credential-Ermittlung gibt es keine erfolgreiche Teilantwort.
- [ ] Ein gültiger Eigentümer ohne exportierbare ConfigMaps oder Secrets erhält eine leere Ressourcenliste. Ungültige Parameter, unbekannte Eigentümer, fehlende Authentifizierung und fehlgeschlagene Kubernetes-Abfragen liefern die in OpenAPI beschriebenen Fehlerantworten ohne Secret-Inhalte.
