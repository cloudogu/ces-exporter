# Automatische CES-Migration

Die automatische Migration überträgt Daten eines CES aus einem Quellcluster in ein vorbereitetes Zielcluster.

## Sprache

**Ausgewählte Plattform-Komponente**

Plattform-Komponente, deren Zustand nach den Auswahlregeln der gemeinsamen Discovery zur automatischen Migration gehört.

**Installierte Version**

Version eines Dogus oder einer Plattform-Komponente, die im jeweiligen Cluster tatsächlich ausgerollt ist.

**Ressourceninventar**

Bestand der installierten Dogus und Plattform-Komponenten eines Clusters mit den für die **Systemgleichheit** verwendeten Versionswerten. Das Inventar enthält auch die Identitäten und **Soll-Replikazahlen** der V3-Workloads.

**Soll-Replikazahl**

Vorgesehene Anzahl an Replikaten eines einzelnen Workloads. Sie umfasst den Kubernetes-Standardwert, wenn die Replikazahl nicht ausdrücklich angegeben ist.

**Systemgleichheit**

Übereinstimmung von Quelle und Ziel in den für die automatische Migration geprüften Beständen, Versionswerten und V3-Soll-Replikazahlen.

**Workload-Identität**

Kubernetes-Art und Kubernetes-Name eines Workloads innerhalb seines Dogus. Sie erlaubt die Zuordnung desselben Workloads zwischen Quelle und Ziel.
