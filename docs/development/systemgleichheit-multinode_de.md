# Systemgleichheit vor der automatischen Multinode-Migration

Technische Spezifikation für `ces-exporter` und `ces-importer`.

## Inventarvertrag

Der CES-Exporter erweitert `GET /v2/resources` auf Basis von `feature/77-V2-ExporterAPI`. Die Antwort ist ein JSON-Array aller installierten Dogus und Plattform-Komponenten im betrachteten CES. Ressourcen erscheinen auch ohne PVC. Der Importer ermittelt das Zielinventar mit demselben Datenmodell und derselben Discovery-Logik direkt aus dem Zielcluster.

| Daten | Semantik |
| --- | --- |
| `ownerType`, `ownerName` | Typ `dogu` oder `component` und `metadata.name` der CR. Zusammen identifizieren sie eine Ressource im Inventar. |
| `category` | `doguv2`, `doguv3` oder `component`. Für Dogus bedeutet eine fehlende oder leere `spec.doguApiVersion` V2. |
| `version` | Für V3-Dogus die konfigurierte Version aus `Dogu.spec.version`. Für V2-Dogus und Komponenten gilt die bisherige Semantik der installierten Version. |
| `doguName` | Name des Dogus. Bei V2 enthält er, soweit verfügbar, den Dogu-Namespace für die bisherige Namensnormalisierung und die Behandlung von `official/nginx`. |
| `workloads` | Pflichtliste für V3-Dogus. Jede enthaltene Identität aus `kind` und `name` ist pro Dogu eindeutig. Eine leere Liste ist gültig. |
| `desiredReplicas` | Pflichtwert pro V3-Workload. Er stammt aus `.spec.replicas`, ist ganzzahlig und mindestens null. Kubernetes setzt den Standardwert auf `1`. Explizites Skalieren auf `0` bleibt sichtbar. |

Eine Multinode-Quelle könnte folgendes Inventar liefern.

```json
[
  {
    "ownerType": "dogu",
    "ownerName": "redmine",
    "category": "doguv2",
    "doguName": "official/redmine",
    "version": "6.0.6-1"
  },
  {
    "ownerType": "dogu",
    "ownerName": "nexus",
    "category": "doguv3",
    "doguName": "nexus",
    "version": "3.96.4-2",
    "workloads": [
      { "kind": "Deployment", "name": "nexus", "desiredReplicas": 2 },
      { "kind": "StatefulSet", "name": "nexus-db", "desiredReplicas": 1 }
    ]
  },
  {
    "ownerType": "component",
    "ownerName": "k8s-lop-idp",
    "category": "component",
    "version": "1.2.0"
  }
]
```

Die V3-Discovery ermittelt Deployments und StatefulSets auch ohne PVC. Der Dogu-Operator kennzeichnet die Zuordnung am Workload über `k8s.cloudogu.com/dogu.name`. Der Labelwert stammt aus `Dogu.spec.name`, während `ownerName` weiterhin aus `Dogu.metadata.name` kommt. DaemonSets bleiben bei diesem Abgleich vorerst unberücksichtigt. Die Workload-Identität gilt innerhalb des Dogus und ist unabhängig von Cluster-Namespace, UID und Pod-Namen. Bereite oder beobachtete Pods spielen für die Soll-Replikazahl keine Rolle.

Der WIP-Endpunkt liest bei V3-Dogus bereits `Dogu.spec.version`. Die Discovery im Ziel verwendet dasselbe Feld. Eine fehlende oder leere konfigurierte Version ist ein Inventarfehler.

Der Endpunkt dokumentiert Struktur, Pflichtfelder, Beispiele und Fehlerantworten in `docs/development/openapi.yaml`. Bei einem fehlgeschlagenen Discovery-Abruf oder widersprüchlichen Daten liefert er eine Fehlerantwort mit Ressourcenkontext statt eines unvollständigen Inventars. Die PVC-Einträge stehen weiterhin im ressourcenspezifischen Export-Endpunkt.

## Ablauf im CES-Importer

1. Der gemeinsame Ablauf für Test- und finale Migration unterscheidet Classic- und Multinode-Quellen anhand der Systeminformation. Classic → Multinode verwendet den bisherigen Ablauf. Bei einer Multinode-Quelle ist `GET /v2/resources` auch in einem reinen V2-System Pflicht. Ein `404` oder ein anderer fehlgeschlagener Abruf führt dort zum Abbruch.
2. Der Importer ruft das Quellinventar ab, ermittelt das Zielinventar per Discovery und validiert beide Antworten. Doppelte Owner, doppelte Workload-Identitäten, fehlende Pflichtfelder, leere Versionen und fehlerhafte Zuordnungen führen zu einem Fehler. Die ausdrücklich leere Workload-Liste ist gültig. Ein fehlendes Listenfeld oder `null` ist ein unvollständiger Datensatz.
3. Der Importer wendet die konfigurierten `excludedDogus` auf beide Inventare an, für V2- und V3-Dogus gleichermaßen. Für die Ausschlussliste gelten wie bisher einfache und qualifizierte Dogu-Namen. Ausgeschlossene Dogus werden beim Bestands-, Versions- und Workload-Abgleich übergangen. Der V2-Abgleich behält seine bestehenden Regeln bei, einschließlich der Behandlung von `official/nginx`. Die allgemeine Komponentenprüfung verwendet weiterhin die bisherige Systeminformation, prüft Bestand und Version von der Quelle zum Ziel und lässt zusätzliche Zielkomponenten zu. Der Exporter filtert `ces-exporter` wie bisher aus der Multinode-Quell-Systeminformation.
4. Der Importer vergleicht V3-Dogus in einem eigenen Abgleich. Der Schlüssel ist das Paar aus `ownerType` und `ownerName`. Ein Dogu auf nur einer Seite oder verschiedene Werte in `Dogu.spec.version` führen zum Abbruch.
5. Für jeden V3-Dogu prüft der Importer die Workload-Identitäten beidseitig und vergleicht je übereinstimmender Identität die Soll-Replikazahl. Zwei Workloads mit Quelle `2/1` und Ziel `1/2` ergeben eine Abweichung, obwohl die Summe übereinstimmt. Zwei erfolgreich ermittelte leere Listen bestehen den Workload-Abgleich.
6. Erst nach erfolgreicher Systemgleichheitsprüfung erreicht der Ablauf die Schritte zum Anhalten der Ziel-Workloads und zum Starten des Import-Jobs. Die Dogu-Daten des bisherigen Systeminformationspfads und die Eingaben zur bisherigen Volume-Vergrößerung sind auf beiden Seiten auf V2-Dogus begrenzt. Die bestehende Vergrößerung verwendet weiterhin die V2-Volume-Daten der Systeminformation.

Fehler benennen die betroffene Seite und, sobald verfügbar, Eigentümertyp und CR-Namen. Bei Workload-Fehlern kommt die Workload-Identität hinzu. Bei Wertabweichungen nennt die Meldung Quelle und Ziel, beispielsweise `Dogu nexus, StatefulSet nexus-db: Soll-Replikazahl Quelle 1, Ziel 2`. Ein Fehler beim Abruf des gesamten Inventars benennt die Seite und den fehlgeschlagenen Zugriff.

## Regressionstests und Abnahme

| Fall | Erwartetes Ergebnis |
| --- | --- |
| Identisches Mischsystem mit V2-Dogu ohne explizite API-Version, V3-Dogus und Komponenten | Systemgleichheit besteht. Der Volume-Resizer erhält ausschließlich V2-Dogus. |
| Reines V2-System auf Multinode | `/v2/resources` wird abgefragt. Einseitiger V2-Bestand und ungleiche V2-Versionen scheitern gemäß bisherigen Regeln. Namensnormalisierung, Ausschlüsse und die Behandlung von `official/nginx` bleiben abgedeckt. |
| Ein ausgeschlossener V2- oder V3-Dogu fehlt auf einer Seite oder hat eine andere Version. Bei einem ausgeschlossenen V3-Dogu unterscheiden sich zusätzlich die Workloads oder Soll-Replikazahlen. | Der Dogu beeinflusst die Systemgleichheit in keinem dieser Fälle. Einfache und qualifizierte Namen in `excludedDogus` werden unterstützt. |
| Classic → Multinode | Der bestehende Ablauf funktioniert ohne Aufruf der Ressourcen-API. |
| V3-Dogu nur in Quelle bzw. Ziel oder unterschiedliche Werte in `Dogu.spec.version` | Fehler nennt Typ und Namen sowie die betroffene Seite bzw. beide konfigurierten Versionen. |
| Allgemeine Komponentenprüfung | Fehlende oder anders versionierte Komponenten aus der bisherigen Quell-Systeminformation führen weiterhin zum Fehler. Zusätzliche Zielkomponenten bestehen diese Prüfung. |
| V3-Workload fehlt auf einer Seite, einschließlich eines Workloads ohne PVC | Fehler nennt Seite, Dogu und Workload. |
| Soll-Replikazahlen `2/1` gegenüber `1/2`, unterschiedliche Pod-Bereitschaft, Standardwert `1` und expliziter Wert `0` | Abweichende Sollwerte scheitern je Workload. Übereinstimmende Sollwerte bestehen bei unterschiedlicher Pod-Bereitschaft. `0` und `1` bleiben unterscheidbar. |
| Explizit leere V3-Workload-Listen, fehlende Listen, doppelte Identitäten und DaemonSets | Zwei leere Listen bestehen. Fehlende Listen und Mehrdeutigkeiten scheitern mit Ressourcenkontext. DaemonSets beeinflussen den Abgleich nicht. |
| Discovery- oder API-Fehler auf Quelle oder Ziel, ungültige Inventardaten oder erkannte Abweichung | Test- und finale Migration brechen vor dem Anhalten der Ziel-Workloads ab. Der Import-Job wird in beiden Varianten nicht angelegt. |

Die Arbeit umfasst die Inventarisierung, Validierung und Einbindung vor dem Import. PVC-Zuordnung, PVC-Vergrößerung für V3 und Komponenten, Änderungen an Replikazahlen oder Installationen sowie der Vergleich von Komponenten-Replikas und Dogu-Konfigurationswerten liegen außerhalb des Tickets.
