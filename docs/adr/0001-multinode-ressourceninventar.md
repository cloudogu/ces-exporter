# Verbindliches Ressourceninventar für Multinode-Migrationen

Jede automatische Migration mit Multinode-Quelle setzt ein erfolgreiches `GET /v2/resources` voraus, auch bei einer reinen V2-Migration. Ein fehlgeschlagener Abruf führt zum Abbruch, damit fehlende Inventardaten keine Freigabe der Migration bewirken. Classic-Quellen verwenden weiterhin den bisherigen Ablauf.

Multinode-Quellen müssen vor der Migration einen Exporter mit der Ressourcen-API bereitstellen. Damit entfällt für bisherige Multinode-Quellen die in Architektur-ADR 0067 vorgesehene Möglichkeit, mit einem älteren Exporter zu migrieren.

Der Importer prüft anhand des Ressourceninventars auch V2-Dogus. Für sie gelten die bisherigen Prüfregeln, einschließlich der V2-Standardsemantik bei fehlender expliziter Dogu-API-Version. Der eigene V3-Dogu-Abgleich prüft Bestand, die konfigurierte Version aus `Dogu.spec.version` und die Soll-Replikazahl je Workload. Die konfigurierten Dogu-Ausschlüsse gelten für beide Dogu-Generationen. Die Komponentenprüfung behält ihre bisherigen Regeln.

Die [technische Spezifikation](../development/systemgleichheit-multinode_de.md) beschreibt den Vertrag und die Regressionstests für beide Repositories.
