# Admission-Webhook des CES-Exporters

Der mutierende Admission-Webhook ergänzt neu erstellte Pods in einer Multinode CES um einen rsync-Sidecar, wenn der Export-Modus aktiviert ist. Der Sidecar stellt die für die Migration ausgewählten PVC-Daten schreibgeschützt bereit, damit der CES-Importer sie per SSH abrufen kann.

## Aktivierung und Exportmodus

Im Helm-Chart ist der Webhook standardmäßig aktiviert (`webhook.enabled: true`). Das Chart richtet den Webhook-Service, die `MutatingWebhookConfiguration` und die TLS-Ressourcen ein. Der Kubernetes-API-Server sendet beim Erstellen eines Pods im Release-Namespace einen `AdmissionReview` (`admission.k8s.io/v1`) per HTTPS an `/mutate-pods`. Der Service leitet Port `443` an den HTTPS-Listener des Exporters auf Port `9443` weiter. [Helm-Werte](../../k8s/helm/values.yaml) · [Webhook-Template](../../k8s/helm/templates/export-webhook.yaml)

Für die Injektion muss außerdem im selben Namespace die ConfigMap `ces-exporter-webhook-config` mit `data.exportMode: "true"` vorhanden sein. Der Handler liest die ConfigMap bei jeder passenden Anfrage. Änderungen am Exportmodus wirken sich auf nachfolgende Pod-Erstellungen aus. Fehlt die ConfigMap oder hat `exportMode` einen anderen Wert, lässt der Webhook den Pod ohne Patch zu. [Handler](../../internal/exportwebhook/handler.go)

Bei aktiviertem Webhook startet der über `env.exportCron` konfigurierte Multinode-Cron-Job und setzt `data.exportMode` planmäßig auf `"true"`. Fehlt die ConfigMap, legt er sie an. Danach ermittelt er über die Discovery die Pods, die ausgewählte PVCs verwenden, und ersetzt sie einzeln. Vor dem Löschen des nächsten Pods wartet er bis zu zehn Minuten darauf, dass der Ersatz-Pod vom selben Controller erzeugt wurde, den Sidecar enthält und `Ready` ist. Pods mit bereits injiziertem Sidecar werden übersprungen, sobald sie bereit sind. Ein Fehler oder eine Zeitüberschreitung beendet den Lauf und erscheint im Exporter-Log. [Cron-Job](../../export/cronjob.go) · [Pod-Ersetzung](../../export/pod_restart.go)

Ist ein Workload mit einem ausgewählten PVC auf null Replikate skaliert, bleibt er gestoppt. Der Cron-Job protokolliert Workload und PVC als Fehler und beendet den Lauf vor der ersten Pod-Ersetzung. [Pod-Ersetzung](../../export/pod_restart.go)

## Ablauf der Sidecar-Injektion

1. Der Handler übergibt den Pod aus der Admission-Anfrage an `ResolvePod`. Die Discovery ermittelt anhand der Pod-Spezifikation und des zugehörigen Workloads, welche PVCs für die Migration ausgewählt sind. Sie kann den Pod schon vor dem Speichern durch Kubernetes auswerten. Ergibt die Abfrage keine passenden Volumes, entfällt die Injektion. [Discovery](discovery_de.md) · [Handler](../../internal/exportwebhook/handler.go)
2. Der Handler prüft vor der Rückgabe des Patches, ob der öffentliche SSH-Schlüssel des Importers in der konfigurierten ConfigMap vorliegt. Standardmäßig erwartet er `publicKey` in `ces-importer-public-key`. Der Sidecar bindet den Schlüssel schreibgeschützt als `/root/.ssh/authorized_keys` ein. [Helm-Werte](../../k8s/helm/values.yaml) · [Handler](../../internal/exportwebhook/handler.go) · [Patch-Erzeugung](../../internal/exportwebhook/patch.go)
3. Der Webhook liefert einen JSON-Patch, den der API-Server vor dem Speichern auf den Pod anwendet. Der Patch ergänzt den Container `ces-exporter-sidecar`, das ConfigMap-Volume für den SSH-Schlüssel und die Annotation `k8s.cloudogu.com/exporter-injected: "true"`. Der Sidecar verwendet die vorhandenen Pod-Volumes und bindet jeden ausgewählten PVC einmal schreibgeschützt unter `/export/<pvc-name>` ein. Bei einem bereits markierten Pod mit vorhandenem Sidecar entfällt ein weiterer Patch. [Patch-Erzeugung](../../internal/exportwebhook/patch.go)

Schlägt die Injektion fehl, etwa weil der SSH-Schlüssel fehlt oder die Discovery einen Fehler meldet, protokolliert der Handler den Fehler und antwortet mit `allowed: true` und einer Warnung ohne Patch. Kann der API-Server den Webhook nicht erfolgreich aufrufen, setzt er die Pod-Zulassung wegen `failurePolicy: Ignore` fort. [Handler](../../internal/exportwebhook/handler.go) · [Webhook-Template](../../k8s/helm/templates/export-webhook.yaml)

## TLS-Zertifikat

Der Admission-Webhook bekommt sein TLS-Zertifikat von **cert-manager** über ein Kubernetes-Secret. Für den aktivierten Webhook müssen cert-manager und sein `cainjector` im Cluster verfügbar sein.

1. Bei `webhook.enabled: true` legt Helm einen `SelfSigned`-Issuer und ein `Certificate` an. cert-manager stellt das selbstsignierte Zertifikat für `<webhook-service>.<namespace>.svc` aus und speichert es samt privatem Schlüssel im Secret `<webhook-service>-tls`. [Webhook-Template](../../k8s/helm/templates/export-webhook.yaml)
2. Das Deployment mountet das Secret schreibgeschützt unter `/etc/ces-exporter-webhook` und setzt `EXPORT_WEBHOOK_CERT_DIR` auf dieses Verzeichnis. Der Go-Server liest `tls.crt` und `tls.key` bei jedem neuen TLS-Handshake. Dadurch greift ein erneuertes Zertifikat nach Aktualisierung des Mounts ohne Pod-Neustart. [Deployment-Template](../../k8s/helm/templates/deployment.yaml) · [HTTPS-Server](../../server_webhook.go)
3. Damit der Kubernetes-API-Server dem Zertifikat vertraut, befüllt cert-managers `cainjector` über die Annotation `cert-manager.io/inject-ca-from` das `clientConfig.caBundle` der `MutatingWebhookConfiguration`. Die Annotation verweist auf das `Certificate` im Release-Namespace. [Webhook-Template](../../k8s/helm/templates/export-webhook.yaml)
