# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]
- [#86] Include confirmed PVC capacities in `GET /v2/resources` and support Dogu exclusions during migration discovery.
- [#74] add discovery for getting pvc for doguV2, doguV3 and labeled components
- [#77] add v2 exporter API routes:
  - `GET /v2/resources` and `GET /v2/export/{ownerType}/{ownerName}` for Multinode instances
  - `GET /v2/export/mode` that reports whether all export Pods run with an exporter sidecar
  - `POST /v2/export/{ownerType}/{ownerName}/{endpointId}` that switches the exporter Service to the source Pod of an export endpoint and returns the connection once its sidecar announces the endpoint ID in the SSH banner
- [#77] the admission webhook passes each exporter sidecar its endpoint ID as `DOGU_NAME`, which the sidecar shows in its SSH banner, also for components
- [#77] on Multinode, `v1` API (`/export/mode`, `/export/dogu`) uses the export provisioning of the admission webhook instead of the export mode of the dogu operator; `volumePath` is therefore `/export/<pvc>` instead of `/data`
- [#77] the exporter Service initially selects no Pod by the endpoint label instead of `dogu.name`, and the gateway network policy admits all Pods with an export endpoint
- [#84] Add Multinode configuration export for V3 dogus and stateful components.

## [v3.1.1] - 2026-11-10

### Security
- [#70] Update Alpine to 3.24.4 and Go to 1.27.3 to address several CVEs
- [#70] Restrict exporter SSH access to public-key authentication, including root logins

## [v3.1.0] - 2026-10-15
### Fixed
- [#68] Check Dogu exporter SSH readiness through the internal CES gateway address instead of the public address
### Added
- [#68] Add NetworkPolicies allowing the exporter to reach the gateway and the gateway to reach Dogu exporter sidecars
### Changed
- [#68] For multinode export, handle the backup operator API being absent so the exporter does not depend on the backup operator


## [v3.0.0] - 2026-07-22
> [!IMPORTANT]
> Breaking change!
> Added dependency to k8s-exposition-crd, k8s-ces-gateway and k8s-service-discovery

### Added
- [#64] Add exposition to open port 7022 for Multinode-Multinode Migrations
- [#64] Added RBACs to create configmaps, to be able to enable the maintenance mode when the configmap is not present 

### Fixed

## [v2.0.0] - 2026-02-27
> [!IMPORTANT]
> Breaking change!
> New compatible versions of k8s-service-discovery and k8s-ces-assets are required.

### Changed
- [#99] Write maintenance mode to special `maintenance` ConfigMap
  - Previously, the maintenance mode was stored in the global config,
    which caused Dogus to restart unnecessarily.

## [v1.3.1] - 2026-02-17
### Security
- [#59] Fix Golang stdlib CVE-2025-68121

## [v1.3.0] - 2025-12-18
### Changed
- [#57] Added support for Docker v29

## [v1.2.1] - 2025-08-07
### Fixed
- [#55] ufw-check in post-install script

## [v1.2.0] - 2025-07-15
### Added
- [#51] add metadata mapping for logLevel

## [v1.1.1] - 2025-07-14
### Fixed
- [#53] Include certificate key in global config in mn

## [v1.1.0] - 2025-07-04
### Fixed
- [#43] Exclude ces-exporter from multinode system info 
- [#45] checking dogu health when checking export-mode
- [#47] Use correct data-path for export-dogu
- [#47] Wait for sidecar-container of export-service to be available when changing the service

## [v1.0.0] - 2025-06-23
- 🎉🎉 First release 🎉🎉

### Fixed
- Do not error when deactivating already deactivated maintenance mode [#38]
### Changed
- Interpret volumeIncreaseFactor as a factor instead of percentage. [#34]

## [v0.0.4] - 2025-06-12
### Changed
- BackupSchedules are only returned when the backup is active [#32]

### Fixed
- Rename BackupSchedule name to be a valid lowercase RFC 1123 subdomain [#32]

## [v0.0.3] - 2025-05-23
### Fixed
- Do not add binary to debian-package
- Rename systemctl start-script
- Return correct dogu-volume-path in export-api

## [v0.0.2] - 2025-05-21
### Changed
- Update makefiles to 9.8.0
- Implement system info endpoint [#6]
- implement maintenance mode endpoint [#18]
- Implement export mode endpoint for multinode [#14] and classic mode [#20]
- Implement configuration endpoint for classic ces [#16]

### Added
- New Make-Target (`make debian`) to build a debian package to install the exporter in a classic CES [#12]
  - This also contains several refactorings to make the application run without a kubernetes environment

### Fixed
- Use full dogu-name in the system-info api-endpoint of the multinode-exporter 
- Registration with registrator 
- Error getting backup schedules when backup-dogu was not installed

## [v0.0.1] - 2025-03-14
- initial release
