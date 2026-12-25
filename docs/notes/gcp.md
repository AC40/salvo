# The Google Cloud provider

This file explains `internal/provider/gcp`: how the Salvo model maps to Compute Engine, how a server deletes itself, and where Google Cloud forced a choice.

**Not tested on the real cloud.** The unit tests run against a fake Compute Engine server in the package. The section [What only a live run can confirm](#what-only-a-live-run-can-confirm) lists every point that the fake cannot prove, and how to run the live test. A report of a live run is a very useful contribution.

## How the model maps to Compute Engine

| Salvo | Compute Engine |
| --- | --- |
| Location | A zone, for example `europe-west4-a`. A region (`europe-west4`) is refused with a hint. |
| Server | An instance. Its boot disk has 64 GB, the type `pd-balanced`, the name of the instance, and `autoDelete: true`. |
| Volume | A zonal disk of the type `pd-balanced`, attached with the device name `salvo-home` and `autoDelete: false`. |
| Image | A global custom image, made from the boot disk of a stopped instance. Its data is stored in the region of the zone. |
| Labels | Labels, on instances, disks (boot disks too) and images. |

The ID of a server, a volume and an image is its name. `Volume.Attached` is the name of the instance. A server that is made again with the same name has the same ID. So the ID does not tell an old server from a new one. Use `Server.Created` for that.

`Account.ID` and `Account.Name` are both the project ID. Compute Engine does not return the display name of a project.

## What the agent and the image recipe rely on

### Machine config

The agent reads it from the metadata server. The header is required.

```
GET http://metadata.google.internal/computeMetadata/v1/instance/attributes/salvo-config
Metadata-Flavor: Google
```

The body is `ServerSpec.UserData`, byte for byte, with no encoding. The key is always there. It is empty when the server was made without user data.

### The volume

The volume shows up as `/dev/disk/by-id/google-salvo-home`. The second hint is `/dev/disk/by-id/scsi-0Google_PersistentDisk_salvo-home`. The first path comes from udev rules in the guest packages of Google, which the Ubuntu images of Google hold. The image recipe must not remove the package `google-guest-configs` (or `gce-compute-image-packages`).

The boot disk is `/dev/disk/by-id/google-salvo-boot`.

After `ResizeVolume` the disk is larger and the file system is not. The agent grows the file system at the next boot.

### The admin user

The provider sets four metadata keys: `salvo-config`, `ssh-keys`, `enable-oslogin=FALSE` and `block-project-ssh-keys=TRUE`. `ssh-keys` holds one line per key: `salvoadmin:<key>`. The guest agent of Google (the package `google-guest-agent`) reads it, makes the user `salvoadmin`, puts it into the group `google-sudoers` (sudo without a password), and writes the keys. This happens some seconds after boot, and again each time the metadata changes. The image recipe keeps the guest agent.

### Self-destruct: how a server deletes itself

`SelfDestructSecrets` returns nil. A server that was made with `ServerSpec.SelfDestruct` runs as the default compute service account of the project, with the access scope `https://www.googleapis.com/auth/compute`. The agent needs HTTP only (`internal/agent/destroy_gcp.go`). Each call to the metadata server needs the header `Metadata-Flavor: Google`.

1. Get a token.

   ```
   GET http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token
   Metadata-Flavor: Google
   ```

   Answer, status 200: `{"access_token":"ya29...","expires_in":3599,"token_type":"Bearer"}`. Status 404 means that the server has no service account: it was made without `SelfDestruct`.

2. Get the project ID, the zone and the instance name. All three answer with plain text.

   ```
   GET http://metadata.google.internal/computeMetadata/v1/project/project-id
   GET http://metadata.google.internal/computeMetadata/v1/instance/zone
   GET http://metadata.google.internal/computeMetadata/v1/instance/name
   ```

   The zone comes as `projects/<project number>/zones/<zone>`. Take the part after the last `/`.

3. Delete the instance.

   ```
   DELETE https://compute.googleapis.com/compute/v1/projects/<project-id>/zones/<zone>/instances/<name>
   Authorization: Bearer <access_token>
   ```

   Status 200 with a JSON operation in the body means that Google took the request. Google then sends the shutdown signal to the system, waits for it (normally up to about 90 seconds), and deletes the instance. The boot disk goes with it. The volume stays.

The agent stops everything that writes to the volume and unmounts it before step 3. The delete is not instant, but nothing may count on the time.

**When the delete answers 403.** The body says `Required 'compute.instances.delete' permission`. The scope on the server only limits what the service account may do. The account also needs a role with that permission. In older projects the default compute service account has the role Editor, and the delete works. Newer organizations do not give this role any more (organization policy `iam.automaticIamGrantsForDefaultServiceAccounts`). The user fixes it once per project:

```
gcloud projects add-iam-policy-binding PROJECT_ID \
  --member="serviceAccount:$(gcloud projects describe PROJECT_ID --format='value(projectNumber)')-compute@developer.gserviceaccount.com" \
  --role="roles/compute.instanceAdmin.v1"
```

The agent reports a 403 in its status and names the role. It tries the delete again every 5 minutes, so the server goes away after the user has given the role. `salvo doctor` does not check for the role today. It could: a server can call `POST .../instances/<name>/testIamPermissions` with `{"permissions":["compute.instances.delete"]}` and the same token.

The provider cannot make this grant. It needs the right to change the IAM policy of the project, which the role Compute Admin does not hold.

**When `CreateServer` with `SelfDestruct` fails.** Two causes:

- The account of Salvo may not use the default compute service account. The error names the role Service Account User (`roles/iam.serviceAccountUser`). The setup steps ask for this role.
- The project has no default compute service account (somebody deleted it). The error of Google passes through. The user restores the account or makes the machine without self-destruct.

**Security note.** With the role above, every Salvo server may delete every instance in the project, not only itself. With the role Editor it may do everything in Compute Engine. A service account of its own for Salvo servers, with a custom role, would be tighter. `Prepare` cannot make it today, because it would need IAM rights that the setup steps do not ask for.

### Spot servers

A Spot server is made with `instanceTerminationAction: DELETE`. When Google takes the capacity back, the system gets the shutdown signal and about 30 seconds, and then the instance is deleted. The volume stays. A server can see it coming:

```
GET http://metadata.google.internal/computeMetadata/v1/instance/preempted?wait_for_change=true
Metadata-Flavor: Google
```

The answer changes from `FALSE` to `TRUE`. The agent does not watch this today. The volume is then not unmounted cleanly, and the next boot replays the journal of the file system.

## Where Google Cloud differs from the provider contract

The contract is `internal/provider/provider.go`.

### Six machine families are listed as not available

C4, C4A, C4D, N4, N4A and N4D take Hyperdisk only. They cannot attach a `pd-balanced` disk (source: "Machine series support" in the Persistent Disk documentation of Google). A Salvo volume is `pd-balanced`, and a volume outlives servers of different types, so it needs one disk type that all offered types take. Hyperdisk Balanced is no answer, because E2, T2D and T2A do not take it.

So `Offers` lists these families with their prices and `Available: false`, and `CreateServer` refuses them with a message that says why. For arm64 this leaves T2A, which exists in few regions (`us-central1`, `europe-west4`, `asia-southeast1`).

To offer the newer families, the contract needs a disk class on the volume, or a field on `Offer` that says which volumes a type takes. Then a machine could be pinned to them with a Hyperdisk volume. This is not built.

### `Offer.Hourly` holds more than the machine type

`Hourly` and `SpotHourly` are the cost of one hour of a running Salvo server:

```
vCPUs x vCPU price + GB x memory price        (the price that Google lists for the type)
+ 64 GB boot disk (pd-balanced, per month / 730)
+ one external IPv4 address (0.005 per hour, 0.0025 for Spot)
```

For `e2-standard-8` in `europe-west4` that is 0.310 instead of 0.295. The reason: the session ledger multiplies hours by this number, and the disk and the address are charged for every second that the server exists. `Offer.DiskGB` is 64. The volume is not in the price.

`e2-medium` shows 2 vCPUs and Google charges it for 1. It is the only shared-core type that is offered. `e2-micro` and `e2-small` are left out.

### Where prices come from

1. **The Cloud Billing Catalog API** (service `6F81-5844-456A`), read live. It works when the Cloud Billing API is on in the project. A Provider reads it once and keeps it in memory. One read is several requests of up to 5000 SKUs each, because the list has tens of thousands of SKUs. The time for it is not measured. The provider gives it 30 seconds and then uses the table. The engine keeps the offers in its state folder between runs of the CLI.
2. **The table in `pricetable.go`**, with prices of 2026-12-13. It is used when the catalog cannot be read, and for a family that the catalog does not hold for the region. Spot prices change up to once a month, so the Spot prices of the table are estimates.

The method `(*gcp.Provider).PriceInfo(ctx, location)` says which source was used and why. It is not in the contract. `Volume.Monthly` never calls the network: it uses the catalog when it is in memory and else the table.

With a login of a person (Application Default Credentials), the catalog needs a quota project in the credentials file (`gcloud auth application-default set-quota-project`). Without it the prices come from the table.

To update the table: download `machine-types-regions.csv` from gcloud-compute.com and the `pricing.yml` of the project `Cyclenerd/google-cloud-pricing-cost-calculator`, fit a vCPU and a memory price per family in `us-central1`, and take the ratio of each region to that. `TestLivePrices` prints how far the table is from the catalog.

### Quota errors are "no capacity"

A quota error (`QUOTA_EXCEEDED`, HTTP 403 with the reason `quotaExceeded`) gives `ErrNoCapacity`, together with `ZONE_RESOURCE_POOL_EXHAUSTED` and "does not have enough resources". Compute Engine has quotas per family (`N2_CPUS`, `C3_CPUS`), so another type can work. A project at its total CPU quota fails for every type, and the engine then goes through its offers before it reports the error. The message of Google is kept.

Too many requests (HTTP 429, `rateLimitExceeded`) is neither `ErrNoCapacity` nor `ErrUnauthorized`.

### The network and the firewall rule have no labels

Networks and firewall rules cannot carry labels on Google Cloud. The rule `salvo-allow` and the network `salvo` carry `managed-by=salvo` in their description instead. `Prepare` rewrites a rule only when it has this marker. A rule `salvo-allow` without the marker is left alone: it is used when it does the right thing, and else `Prepare` returns an error that names it.

`Inventory` does not show the rule or the network, and no call of the contract deletes them. Both are free. The same gap exists on Hetzner, see [hetzner.md](hetzner.md#the-contract-has-no-call-that-removes-an-ssh-key-object).

### Salvo makes a network of its own

The contract says: tcp 22, udp 41641 and ping, and nothing else. The network `default` of a project comes with more open rules for all its instances: `default-allow-rdp` (tcp 3389 from everywhere) and `default-allow-internal`. So `Prepare` always makes the network `salvo` in auto mode (a subnet in every region), and the rule `salvo-allow` is the only one there. A network with that name and without the marker `managed-by=salvo` in its description is refused.

The keys in the metadata of the project do not open a Salvo server: each server has `block-project-ssh-keys=TRUE`.

### A resource with a Salvo name that Salvo did not make

When an instance, a disk or an image has the asked name and lacks the label `managed-by=salvo`, `GetServer` and `GetVolume` return an error that says so (not `ErrNotFound`), `EnsureVolume` and `CreateServer` refuse to use it, and `Stop`, `Delete` and `Resize` change nothing. This is the same as on Hetzner.

### `CreateServer` cleans up after a failed create

When Google takes the insert request and the operation then fails, the provider deletes the instance if it exists, so that the engine can try the next type with the same name. When the context ends during the wait, it does not clean up, and the next `DeleteServer` removes the instance.

`CreateServer` runs `Prepare` itself when the firewall rule is missing.

### Lists send no label filter

The list calls ask for all instances, disks and images of the project and keep what has the label. The documented filter is `labels.KEY:VALUE`, and the documentation does not say how it reads a key with a hyphen, such as `managed-by`. A filter that Google accepts and reads in another way would give an empty inventory with no error. In a project with thousands of foreign instances the inventory takes some requests more. After a live test of `filter=labels.managed-by:salvo`, the filter can be added to the three list calls in `image.go`.

### Small points

- `Images(location)` does not use the location. Custom images are global, and `Image.Location` is empty. `Images` leaves out images that are not `READY`. `Inventory` shows them.
- `Detect` returns the content of a service account key that `GOOGLE_APPLICATION_CREDENTIALS` names, so that the provider works where the variable is not set (the macOS app). For a login of a person it returns the project only, and the provider reads the credentials file of gcloud itself.
- `StopServer` leaves the instance in the state that Google calls `TERMINATED`. It maps to `ServerStopped`.
- A server without `SelfDestruct` has no service account at all.

## What only a live run can confirm

The quick way is the script. It makes a project of its own, runs both tests below in it, and deletes the project again:

```
gcloud auth login
gcloud auth application-default login
scripts/gcp-live-test.sh
```

Or run the two tests in a project of yours. The first costs a few cents. The second costs nothing.

```
GCP_PROJECT_ID=... GCP_SERVICE_ACCOUNT_JSON_FILE=... \
  go test -tags live -run 'TestLive$' -timeout 40m -v ./internal/provider/gcp/
GCP_PROJECT_ID=... GCP_SERVICE_ACCOUNT_JSON_FILE=... \
  go test -tags live -run TestLivePrices -v ./internal/provider/gcp/
```

Without `GCP_SERVICE_ACCOUNT_JSON_FILE`, the tests use the Application Default Credentials. Other variables: `GCP_ZONE` (default `europe-west4-a`), `GCP_ARCH`, `GCP_SKIP_IMAGE=1`.

The request shapes follow the REST reference and the generated Go client (`google.golang.org/api/compute/v1`, version 0.319.0). These points rest on reading, not on a real answer:

Login and guest system:

1. The guest agent on the image `ubuntu-2404-lts-amd64` makes the user `salvoadmin` from `ssh-keys` in the form `salvoadmin:<key> <comment>`, with sudo without a password, within the 4 minutes that the conformance test waits.
2. `enable-oslogin=FALSE` on the instance wins over OS Login that is turned on for the project. An organization policy that forces OS Login makes the create fail.
3. The volume is at `/dev/disk/by-id/google-salvo-home`, with no file system, also on the families that attach disks over NVMe (c3, c3d).
4. The system on a 64 GB boot disk grows its root file system from the 10 GB of the Ubuntu image by itself.

Create:

5. For c3 and c3d the API chooses the NVMe disk interface and the gVNIC network card by itself. The request sets neither.
6. When the insert operation is `DONE`, the instance has its `natIP`. The provider looks again for 2 minutes when it does not.
7. A Spot request with `provisioningModel: SPOT`, `instanceTerminationAction: DELETE`, `automaticRestart: false` and `onHostMaintenance: TERMINATE` together is accepted.
8. `serviceAccounts: [{email: "default", scopes: [".../auth/compute"]}]` is accepted, and the self-destruct recipe above works from inside the server. The conformance test makes its server with `SelfDestruct`, so a missing role Service Account User shows up there.
9. An access config with only a name and the type `ONE_TO_ONE_NAT` gives an ephemeral address, in the default network tier of the project.
10. The partial URLs that the provider sends (`projects/<p>/zones/<z>/machineTypes/<t>`, `.../diskTypes/pd-balanced`, `.../disks/<name>`, `projects/<p>/global/images/<name>`, `projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64`) are accepted. The reference lists these forms.

Network:

11. A new auto mode network lists its subnets in the field `subnetworks`, and an instance can be made in it as soon as the subnet of the region is in that list. `Prepare` waits up to 3 minutes for it.
12. `firewalls.update` (PUT) with the full rule and no fingerprint replaces the rule.
13. `zones.get` for a zone that does not exist answers 400 or 404. Both give the message "no zone with the name".

Delete, stop, image:

14. When the delete operation is `DONE`, the disk has no users any more. The provider checks it and waits up to 3 minutes.
15. `images.insert` from the boot disk of a `TERMINATED` instance works without `forceCreate`, takes labels, and takes a region name in `storageLocations`. The image has the architecture and the guest OS features of the disk.
16. A disk of 10 GB is allowed, and a resize from 10 to 11 GB works on a disk that is not attached.

Errors:

17. The codes and texts: `ZONE_RESOURCE_POOL_EXHAUSTED`, `ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS` and `QUOTA_EXCEEDED` in a failed operation, the reason `quotaExceeded` with HTTP 403, the reason `accessNotConfigured` when the API is off, and the text `Required '<permission>' permission` when a role is missing.
18. `projects.get` with the field mask `name` works with the role Compute Admin.

Offers and prices:

19. `machineTypes.list` returns `architecture`, `isSharedCpu` and `deprecated` as the reference says. Types with local SSDs are found by the suffix `-lssd` or by `bundledLocalSsds.partitionCount`.
20. The SKU descriptions of the catalog. The provider reads `<family name> Core running in <place>` and `... Ram running in <place>`, with `Spot Preemptible ` in front for Spot, the units `h` and `GiBy.h`, the usage types `OnDemand` and `Preemptible`, `Balanced PD Capacity...` with the unit `GiBy.mo`, and `External IP Charge on a Standard VM` / `... on a Spot Preemptible VM`. The family names are in `offers.go`. They come from the SKU mapping of the google-cloud-pricing-cost-calculator project, not from a call. `TestLivePrices` fails when the catalog gives no price, when a family has no Spot price, or when the table is more than 5 % off.
21. The field mask of the catalog request is accepted.
22. `e2-medium` is charged as 1 vCPU and 4 GB of the E2 prices.

## The tests

`go test ./internal/provider/gcp/` needs no network. `fake_test.go` is a Compute Engine and Billing Catalog server in memory, and the clients point at it with `option.WithEndpoint` and `option.WithoutAuthentication`.

- `TestContract` runs the steps of `conformance.Run` in the same order with the same checks. The steps that need SSH are checked on the request that the provider sent.
- The fake keeps to rules of the real API: name and label syntax, the three URL forms, required fields, one boot disk, which family takes which disk type, a disk in use cannot be deleted or attached twice, an image needs a stopped instance, operations are done after one or more waits, and a field mask returns only the fields that were asked. The last rule catches code that reads a field that it did not ask for.
- Other tests: the request of `CreateServer` field by field, Spot, self-destruct, arm64, the price math from SKUs and from the table (against published prices of 14 machine types), every error mapping, `Prepare` on six kinds of project, foreign resources, paging, operations that take long or never end, a cancelled context on every method, and `Detect`.
