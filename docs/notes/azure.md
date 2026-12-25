# The Azure provider

This file explains `internal/provider/azure`: what Salvo makes on Azure, how a server deletes itself, and which facts about Azure shaped the code. Everything marked **verified** was run on a real Azure subscription on 2026-12-16, in the region `swedencentral`, with Ubuntu 24.04 (image build 24.04.202612110). The last section lists what was not verified.

To run the live tests, sign in with the Azure CLI. They cost a few cents. They delete the servers, volumes and images that they made; the resource group `salvo`, the networks and the identity stay and are free.

```
AZURE_SUBSCRIPTION_ID=... go test -tags live -run 'TestLive$' -timeout 40m -v ./internal/provider/azure/
```

Other variables: `AZURE_LOCATION` (default `swedencentral`) and `AZURE_ARCH`. `TestReadOnlyLive` makes nothing and prints how long the reading calls take. `TestSelfDestructLive` checks the self-destruct calls below.

## What Salvo changes in a subscription

- `Prepare` registers the resource providers `Microsoft.Compute`, `Microsoft.Network` and `Microsoft.ManagedIdentity` when they are missing. Without them, a subscription cannot make a virtual machine, a disk or a network. The registration is free, happens once, and changes no existing resource.
- Everything else is in the resource group `salvo`. The one role assignment has the scope of that group.

To remove everything, delete the resource group `salvo`. That deletes the volumes too, with all data on them. To undo a registration, run `az provider unregister -n Microsoft.Compute` (and the same for the others). Do that only when nothing else in the subscription uses them.

## What Salvo makes on Azure

| Thing | Azure resource | Name |
| --- | --- | --- |
| Everything | resource group, tag `managed-by=salvo` | `salvo` |
| Network of a region | virtual network `10.77.0.0/16`, subnet `servers` `10.77.0.0/20` | `salvo-<region>` |
| Firewall of a region | network security group on the subnet | `salvo-<region>` |
| Self-destruct identity | user-assigned managed identity, one for all regions | `salvo-selfdestruct` |
| Server | virtual machine | `salvo-<machine>` |
| Its address | Standard static public IPv4, delete option Delete | `salvo-<machine>-ip` |
| Its network interface | NIC, delete option Delete | `salvo-<machine>-nic` |
| Its system disk | Premium SSD, 64 GB, delete option Delete | `salvo-<machine>-os` |
| Volume | Premium SSD managed disk at LUN 0, delete option Detach, no host cache | `salvo-<machine>-home` |
| Image | managed image `Microsoft.Compute/images`, Generation 2 | `salvo-image-<arch>-<stamp>` |

Firewall rules, inbound: tcp 22, udp 41641, ICMP, and then "deny everything else" at priority 4096. The last rule is needed because Azure adds its own rules that let in all traffic from the same virtual network. With it, two Salvo servers cannot reach each other over the private network; they use Tailscale.

A server also carries the tag `salvo-arch`, so that `GetServer` and `Inventory` know the processor type without a second call.

## Self-destruct: how a server deletes itself

Verified. A server deletes itself with three HTTP calls. The agent makes them in `internal/agent/destroy_azure.go`. It needs no Azure SDK, no stored secret and no client ID.

**1. Get a token** from the metadata service of the machine:

```
GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F
Metadata: true
```

The answer is JSON. Take the string `access_token`. `expires_on` is the end of its life in Unix seconds (as a string); a token lives 24 hours. The agent gets a fresh token for each delete and does not store it on disk.

The request does not name the identity. The server has exactly one, and the metadata service uses it when the request names none (verified). The answer also holds the `client_id` of the identity. On a server with a second identity, the request must name the right one with `&msi_res_id=<resource ID>`, where the resource ID is `/subscriptions/<subscriptionId>/resourceGroups/<resourceGroupName>/providers/Microsoft.ManagedIdentity/userAssignedIdentities/salvo-selfdestruct`; both values come from `http://169.254.169.254/metadata/instance/compute?api-version=2021-02-01`. Also verified, as is the newer spelling `mi_res_id`.

**2. Read the machine's own resource ID:**

```
GET http://169.254.169.254/metadata/instance/compute/resourceId?api-version=2021-02-01&format=text
Metadata: true
```

The answer is plain text: `/subscriptions/<id>/resourceGroups/salvo/providers/Microsoft.Compute/virtualMachines/salvo-<machine>`.

**3. Delete:**

```
DELETE https://management.azure.com<resource ID>?api-version=2024-07-01&forceDeletion=true
Authorization: Bearer <access_token>
```

Azure answers `202 Accepted` with an empty body. The headers `Azure-AsyncOperation` and `Location` hold a URL to follow the operation, and `Retry-After: 10`. The agent does not follow it: the machine is gone a few seconds later. Never write those two headers to a log, because the URL is signed.

Result, measured twice: 6 to 7 seconds after the `202`, the machine, its network interface, its public address and its system disk are gone, and the volume is unattached (`diskState` Unattached, `managedBy` empty).

Rules for this code:

- `forceDeletion=true` does not wait for the guest to shut down. Stop everything that writes to the volume and unmount it **before** the DELETE.
- Every request to `169.254.169.254` needs the header `Metadata: true`, must not go through a proxy, and must not carry an `X-Forwarded-For` header.
- Treat 200, 202 and 204 as success. On 401, the next try gets a new token. On 403 (`AuthorizationFailed`) the identity has no role (see the next section): the agent reports it in `agentapi.Status` and keeps the server. On 409 or 429 (another operation runs on the machine, or too many calls), wait some seconds and try again.
- A role that was given seconds ago can take a few minutes until Azure honors it. A 403 in the first minutes after the very first `salvo up` on a subscription can be that. The agent tries a failed delete again every 5 minutes, so it gets past this.
- The error body of Azure Resource Manager is `{"error":{"code":"...","message":"..."}}`.

`TestSelfDestructLive` in `live_test.go` makes these calls with `curl` on a server that the provider made, and checks the result.

### The role

The identity `salvo-selfdestruct` gets the built-in role **Virtual Machine Contributor** (`9980e02c-c2be-4d73-94e8-173b1dc7cf3c`) on the resource group `salvo`, and nowhere else.

Why this one: of the built-in roles that allow `Microsoft.Compute/virtualMachines/delete`, only Contributor, Owner and a few roles for other products (OpenShift, Avere, Azure Migrate, VM Restore) exist besides it. Virtual Machine Contributor is the narrowest general one. It has no right to delete a public address, and the address is still removed: Azure itself removes the parts that have the delete option Delete, with the rights of the platform. Verified.

What the role allows beyond the delete: the identity can manage every virtual machine in the resource group `salvo`, which includes running a command on another Salvo server. So a person with root on one Salvo server can reach the other servers of the same subscription. All of them belong to the same user, so this is accepted. A custom role with only `virtualMachines/delete` would be narrower, and a role assignment on the single machine narrower still; both need more rights for the person who runs Salvo and more calls at each `salvo up`. Not built.

### When the user may not give roles

`Prepare` tries to make the role assignment. A login without `Microsoft.Authorization/roleAssignments/write` (a plain Contributor) gets a 403 for that step, and `Prepare` still returns nil. Everything works except self-destruct.

`SelfDestructReady` tells whether the role is there. It is not part of the contract, so a caller asks with a type assertion:

```go
if a, ok := p.(interface {
    SelfDestructReady(ctx context.Context, location string) (bool, string, error)
}); ok {
    ready, why, err := a.SelfDestructReady(ctx, location)
}
```

`why` is a text for the user. It says which role is missing, who can give it, and that an idle server keeps running until `salvo down`. The check also accepts a role that somebody gave by hand, and the wider roles Contributor and Owner. `salvo doctor` and `salvo up` show `why`.

## What the agent and the image recipe rely on

All of this is verified.

- **User data:** `curl -sf -H Metadata:true 'http://169.254.169.254/metadata/instance/compute/userData?api-version=2021-01-01&format=text' | base64 -d` prints exactly the bytes of `ServerSpec.UserData`.
- **The volume device:** `/dev/disk/azure/data/by-lun/0`. It exists on servers with the SCSI disk controller (points to `/dev/sdb`) and with the NVMe controller (points to `/dev/nvme0n2`). The package `azure-vm-utils` 0.6.0 of the Ubuntu image makes it. Do not remove that package in the image recipe. `Volume.DeviceHints` has two more paths as a fallback: `/dev/disk/azure/scsi1/lun0` (exists with SCSI only, from the Azure Linux agent) and `/dev/disk/by-id/nvme-MSFT_NVMe_Accelerator_v1.0_SN:_00000_2` (exists with NVMe only).
- **The login on a stock image:** `salvoadmin`, uid 1000, in the group `sudo`, with password-free sudo. cloud-init makes the user and writes `/home/salvoadmin/.ssh/authorized_keys` at the first boot of every server, also on a server from a Salvo image. On a Salvo image the agent mounts the volume on `/home`; the home folder of `salvoadmin` then is under the mount or is hidden by it, depending on the order. The agent opens root for the keys, so the engine does not need `salvoadmin` there.
- **Capture prep:** `cloud-init clean --logs; waagent -deprovision+user -force; sync` (as root; `waagent` is `/usr/sbin/waagent`, WALinuxAgent 2.15). It deletes the user `salvoadmin` with its home folder, the SSH host keys and the root password. The SSH session survives long enough for the command to return 0. A server from the captured image got new host keys and a new `salvoadmin`, and cloud-init reported `done`.
- **The image holds the system disk only.** `CaptureImage` makes the image from the system disk, not from the machine. A builder may have a data disk; it does not get into the image.
- **Billing:** by the second, for at least 60 seconds. Salvo never leaves a server stopped. A machine that is only shut down from inside the guest (not deallocated) costs the full price.

## Sizes, speed and prices

### Sizes with only an NVMe controller cannot start a Salvo image

Verified: Azure refuses to start a managed image on a size that has no SCSI disk controller ("Disk controller type 'NVMe' not supported for user VM image"). Such sizes are all x86 sizes of the generations v6 and v7 (Dsv6, Dasv6, Esv6, Fasv6, Dasv7 and so on) and the ARM sizes of v7.

So `Offers` leaves them out. What is left: all of B v2 (Intel, AMD, ARM), D and E v5 (Intel, AMD, ARM), ARM v6 (Dpsv6, Epsv6), and Fsv2. In `swedencentral` that is 211 offers. `CreateServer` refuses a Salvo image on an NVMe-only size with a plain message, before it makes anything. A stock image on such a size works (verified), so such a size can still run a server from a stock image.

The newer sizes are faster per CPU but not cheaper: in `swedencentral` a Standard_D4as_v7 costs 0.194 USD per hour and a Standard_D4as_v5 0.184. So the loss is speed, not price.

The way to get the newer sizes is to store the image as an Azure Compute Gallery image version with the feature `DiskControllerTypes=SCSI,NVMe`, in place of a managed image. That makes `salvo bake` 5 to 15 minutes slower, because Azure replicates the version. It is not built. For whoever builds it: `Image.Location` can stay as it is, and `CaptureImage`, `Images`, `DeleteImage` and the image reference in `CreateServer` are the only places to change.

### `securityType`

A machine of the security type Trusted Launch cannot become a managed image. The security type has to be Standard, but Azure refuses that value in a request unless the subscription has the preview feature `Microsoft.Compute/UseStandardSecurityType`. So the provider sends no `securityProfile` at all. Azure then makes a machine that reports `securityType: Standard`, and a managed image can be captured from it. Verified.

### Speed

Measured from a laptop in Germany against `swedencentral`:

| Call | Time |
| --- | --- |
| `Check` | 0.3 to 0.9 s (the first call starts the `az` program once) |
| `Locations` | 1.7 s |
| `Offers`, first call | 5 to 8 s |
| `Offers`, again on the same provider value | 0.5 s |
| `VolumeMonthly` | 0.1 to 5 s |
| `Prepare`, everything exists | under 1 s |
| `Prepare`, new region | 15 s |
| `Prepare`, new subscription | plus 1 to 3 minutes, once, for the resource providers |
| `EnsureVolume`, new | 2 s |
| `CreateServer` | 30 s; SSH answers 5 to 10 s later |
| `StopServer` | 7 to 13 s |
| `CaptureImage` | 7 s |
| `DeleteServer` | 4 to 5 s |
| Whole conformance run | 127 s |

The first `Offers` call cannot be faster. It needs the Resource SKUs API, which takes 5 to 6 seconds on Azure's side for one region, and the public price list, which takes 5 to 6 seconds for a query that nobody asked recently. Both run at the same time. The price list also refuses a client that asks too often (status 429); the provider tries again for up to 30 seconds and then returns a plain error. So the engine keeps the offers in its state folder, and `salvo up` uses a list that is up to 10 minutes old.

`CreateServer` does not need `Offers` first. It learns what it needs from the name of the size.

Of the 30 seconds of `CreateServer`, Azure reports the machine as running after about 17 seconds; the rest is the first boot. Returning earlier would not help, because SSH is not up before the boot is done.

### Prices

- `Offer.Hourly` and `Offer.SpotHourly` are the Linux pay-as-you-go prices of the machine in US dollars. They do not include the system disk (a Premium SSD of 64 GB, about 0.015 USD per hour while the server exists) and the public address (about 0.005 USD per hour). The contract has no field for that, so the costs that Salvo shows for an Azure server are about 0.02 USD per hour too low.
- `SpotHourly` is 0 when the size cannot run as Spot, and also when the Spot quota of the subscription is too small for it. A new subscription has a Spot quota of 3 CPUs per region.
- `Available` is false when Azure does not sell the size to this subscription in the region, and when the quota of the family or of the region is too small.
- A Premium SSD is not sold by the gigabyte but in tiers (4, 8, 16, 32, 64, 128, 256, 512, 1024 GB and up). A disk costs the price of the smallest tier that holds it. `VolumeMonthly` returns the price of the 64 GB tier divided by 64 (0.1754 USD in `swedencentral`). `Volume.Monthly` is the exact price of that volume, but only when the provider has the price list in memory; `Inventory` loads it, `GetVolume` does not wait for it and may return 0.
- Growing a volume past a tier limit makes it faster as well as bigger: 64 GB gives 240 operations per second as a base, 128 GB gives 500, 256 GB gives 1100. All sizes up to 512 GB can burst to 3500 for up to 30 minutes.

### Default region

`swedencentral`, not `westeurope`. This was checked in December 2026 on a subscription that had never run a virtual machine. There, West Europe refused about half of the B, D and E sizes and North Europe refused all of them (`NotAvailableForSubscription`). Sweden Central refused none of the sizes that Salvo offers except Fsv2 (187 of 211 offers were available; the rest were Fsv2 and sizes above the CPU quota), and it was about 11 % cheaper than West Europe (Standard_D2s_v5: 0.102 against 0.115 USD per hour).

### Other behavior

- `Prepare` can report what it does through an optional callback: `p.(interface{ SetProgress(func(string)) }).SetProgress(...)`. The live tests use it, the engine does not. A login without the right to register resource providers gets `ErrUnauthorized` with the command for an owner. The automatic registration of the Azure SDK is turned off, so nothing gets registered outside of `Prepare`.
- A resource group named `salvo` without the tag is never adopted. The error says how to tag it.
- `DeleteServer` checks the delete option of the data disks first. If somebody set one to Delete outside of Salvo, it detaches the volume before the delete. Verified.
- `CreateServer` cleans up after a failure: the machine if Azure made one, the network interface, the address, the system disk. It also does this when the caller cancels.
- A second `CreateServer` with the name of an existing server fails and changes nothing. The request to Azure carries `If-None-Match: *` for the case that two processes race.
- IDs are built from names, in one spelling. Azure itself writes the same resource ID as `resourceGroups/salvo` in one answer and `resourceGroups/SALVO` in another.
- `Image.DiskGB` is 0: every server gets a 64 GB system disk, so every size can start every Salvo image (apart from the NVMe rule above).
- A managed image is stored on Standard storage and is billed for the used part of the disk, a few cents per month.

## Why Premium SSD for the volume

A coding workload reads and writes many small files in short bursts. A Premium SSD up to 512 GB saves credits while it is quiet and then gives up to 3500 operations and 170 MB per second for up to 30 minutes, at no extra cost. A Standard SSD costs about half and stops at 500 to 600 operations per second. Premium SSD v2 would be cheaper and faster than both, but in most regions it must sit in one availability zone. Then the server can start only in that zone, and Salvo could no longer take any size with stock in the region. The volume has no zone for the same reason.

## Not verified

- **The service principal login** (tenant ID, client ID, client secret). No test ran with a real app registration. The code path is the standard `ClientSecretCredential`. A registration that does not exist gets a plain `ErrUnauthorized`; that is verified.
- **`Prepare` with a login that may not give roles, live.** It is covered by a unit test with a fake Azure (403 on the role assignment, `Prepare` returns nil, `SelfDestructReady` returns false with the text).
- **Real capacity errors.** No size ran out of stock during the tests. The mapping to `ErrNoCapacity` is covered by unit tests with the documented error bodies of Azure (`SkuNotAvailable`, `AllocationFailed`, `ZonalAllocationFailed`, `OverconstrainedAllocationRequest`, quota).
- **Spot eviction.** A Spot server on ARM was created and checked (priority Spot, eviction policy Delete), but Azure did not evict it. It is not verified that an eviction also removes the network interface and the address. If it does not, the next `DeleteServer` for that name removes them.
- **Regions other than `swedencentral`** for servers. `Offers` and prices were also read for `westeurope`, `francecentral` and `uksouth`.
- **The self-destruct DELETE without `forceDeletion`**, and its answer when the machine is already gone.
- **Online growth of an attached volume.** The conformance test grows the volume while it is detached.
