# Exportmodus aus dem Dogu-Operator entfernen

> Als **Administrator eines Multinode-CES** möchte ich **die Exportmodus-Logik für V2-Dogus aus dem Dogu-Operator entfernen lassen**, damit **Export-Controller und Admission Webhook den Exportmodus für diese Dogus allein steuern**.

#### Wer will es (noch) haben? Wer braucht es (noch)?

- CES-Administratoren, die V2-Dogus aus einem Multinode-CES migrieren.
- Das CES-Entwicklungsteam, das die bisherige Exportmodus-Logik im Dogu-Operator ablöst.

#### Warum wird es gebraucht? Wie ist der aktuelle Zustand?

Der Dogu-Operator wertet für V2-Dogus `spec.exportMode` aus und stellt im Exportmodus den Export-Sidecar bereit. Mit dem Export-Controller und dem Admission Webhook gibt es einen gemeinsamen Mechanismus für V2- und V3-Dogus. Sobald dieser Mechanismus für V2-Dogus im Multinode-Quellcluster bereitsteht, kann die bisherige Logik im Dogu-Operator entfallen. Die DoguV2-Exporter-API wird weiterhin für Classic-zu-Multinode-Migrationen benötigt. [Ticket 02 zum Export-Controller und Admission Webhook](02-AdmissionWebHook.md)

#### Was wünscht sich der Anwender?

- Der Dogu-Operator wertet `spec.exportMode` nicht mehr aus. Das Setzen, Ändern oder Entfernen des Felds löst im Dogu-Operator weder eine Änderung der Workload-Templates oder Export-Mounts noch einen exportbedingten Pod-Neustart aus.
- Bestehende V2-Dogu-CRs mit gespeichertem `spec.exportMode` bleiben lesbar und werden regulär verarbeitet. Das CRD-Schema bleibt für dieses Ticket kompatibel.
- Der reguläre V2-Dogu-Betrieb und der vom Export-Controller und Admission Webhook gesteuerte Exportmodus funktionieren nach der Entfernung weiter. Die DoguV2-Exporter-API bleibt für Classic-zu-Multinode-Migrationen verfügbar.

#### Was soll getan werden?

- [ ] Die Auswertung von `spec.exportMode` und die ausschließlich dafür verwendete Sidecar-, Mount- und Workload-Logik im Dogu-Operator entfernen. Zugehörige, danach ungenutzte Hilfsfunktionen und Konfigurationen im Dogu-Operator bereinigen.
- [ ] Für das Upgrade festhalten, wie ein aktiver Altexport vor der Umstellung beendet wird. Die Entfernung erst ausrollen, wenn der gemeinsame Exportmodus V2-Dogus im Multinode-Quellcluster unterstützt.
- [ ] Die Operator-Tests auf regulären V2-Betrieb mit und ohne gespeichertem `spec.exportMode` ausrichten und den gemeinsamen Exportmodus im Cluster prüfen.
- [ ] Das Feld `spec.exportMode` im CRD-Schema auf deprecated stellen und dokumentieren.

#### Was soll explizit nicht getan werden?

- Endpunkte, Verträge oder Aufrufer der DoguV2-Exporter-API ändern. Änderungen am CES-Exporter und CES-Importer gehören nicht zu diesem Ticket.

---

- [DoR](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfReady)
- [DoD](https://ecosystem.cloudogu.com/smeagol/88QYrgiYb1/master/docs/DefinitionOfDone)
- [Hilfe zur Ticketerstellung](https://ecosystem.cloudogu.com/bluespice/wiki/Team_CES/Definition_von_Tickets)
- [Personas](https://drive.google.com/drive/folders/16-LXwxlg2onntajk9oLG2CzrqWI7bZCe)

## Akzeptanzkriterien

- [ ] Der Dogu-Operator verarbeitet V2-Dogu-CRs mit und ohne gesetztes `spec.exportMode` regulär. Änderungen am Feld lösen keine exportbedingte Anpassung der Workloads oder Pod-Ersetzung durch den Dogu-Operator aus.
- [ ] Bei Aktivierung des gemeinsamen Exportmodus erhält ein betroffener V2-Pod genau einen Sidecar über den Webhook. Nach der Deaktivierung läuft der Workload wieder ohne Export-Sidecar.
- [ ] Die Classic-zu-Multinode-Migration kann die bisherige DoguV2-Exporter-API weiterhin verwenden.
