# The Hetzner provider

This file explains `internal/provider/hetzner`: the points where the provider contract (`internal/provider/provider.go`) does not fit Hetzner Cloud exactly, and what the provider does about each one. The provider was tested on the real cloud, with the live test and with the whole engine.

To run the live test, take a token of a project that is only for tests. It costs a few cents:

```
HCLOUD_TOKEN=... go test -tags live -run 'TestLive$' -timeout 40m -v ./internal/provider/hetzner/
```

## The contract has no call that removes an SSH key object

Hetzner does not take key text when it makes a server. It takes key objects that are stored in the project. So `CreateServer` stores each key from `AuthorizedKeys` that is not in the project yet, under the name `salvo-<first 8 hex digits of the MD5 fingerprint>` and with the label `managed-by=salvo`.

Nothing in the contract deletes such a key object again. Key objects are free, and one user has one Salvo key, so in normal use one object stays in the project. `Inventory` cannot show it, because `Inventory` has no field for keys.

The same is true for the firewall `salvo`. To remove both, delete them in the Hetzner console. A `Cleanup` call in the contract would let `salvo doctor` do it. It is not built.

The live test (`live_test.go`) deletes the key objects that it stored itself, because the conformance test makes a new key pair at each run.

## `Account.ID` is not a project ID

The Hetzner API does not say which project a token belongs to. There is no call that returns a project ID or a project name. `Check` therefore returns an ID that is a short SHA-256 fingerprint of the token (`token-<12 hex digits>`), and the name `Hetzner Cloud project`.

The ID is stable while the token is the same. It changes when the user makes a new token for the same project. So a new ID does not prove a new project.

## `Image.Name` is the description of the snapshot

A Hetzner snapshot has no name, only a description. `CaptureImage` writes `ImageSpec.Name` into the description, and `Image.Name` reads it back. `Image.Location` is always empty, because a snapshot works in every location.

Salvo deletes an image only when it is a snapshot, its description starts with `salvo-`, and it has the labels `managed-by=salvo` and `salvo-role=image`.

## The location argument is not used for names

Server names and volume names are unique in a whole Hetzner project, not per location. `GetServer`, `StopServer`, `DeleteServer`, `GetVolume`, `ResizeVolume` and `DeleteVolume` find the resource by its name and do not look at the `location` argument.

`EnsureVolume` returns an error when the volume exists in another location than the one that was asked, because a volume cannot move.

## A resource with a Salvo name that Salvo did not make

When a server or a volume has the asked name but not the label `managed-by=salvo`, `Get` does not return `ErrNotFound`. It returns an error that says that the resource is not Salvo's. `ErrNotFound` would make the engine try to create it, and that create would fail with a less clear message. `Delete` returns the same error and deletes nothing.

`DeleteServer` also refuses when a volume that Salvo did not make is attached to the server. The delete would detach that volume.

## `CreateServer` deletes the server when a later step fails

Hetzner can accept the create call and then fail the action, for example with a placement error. The server object exists at that moment. `CreateServer` deletes it (and frees the volume) before it returns `ErrNoCapacity`, so that the engine can try the next server type with the same name.

When the context ends during the wait, `CreateServer` does not delete the server. The error says that the server can exist. The next `DeleteServer` removes it.

## Errors that come with the status 403 but are not about the token

A 401 or 403 normally means `ErrUnauthorized`. The error codes `resource_limit_exceeded` (the project is at its server limit) and `rate_limit_exceeded` are not about the token. The code expects that Hetzner sends the first one with the status 403. Not verified: no such answer came from the live API. The provider looks at the error code first for these two, and gives a message about the limit, without `ErrUnauthorized`. Every other 401 or 403 is `ErrUnauthorized`.

## What counts as "no capacity"

`CreateServer` returns `ErrNoCapacity` for:

- the error code `resource_unavailable`,
- the error code `placement_error`, at the call or in the create action,
- another error whose message says "out of stock", "sold out", "no capacity", "insufficient capacity", "not enough capacity", "currently unavailable" or "unsupported location for server type".

`resource_limit_exceeded` is not "no capacity": another server type would hit the same limit.

## Stock data

`Offer.Available` comes from `server_types[].locations[].available` (in hcloud-go: `ServerType.Locations[].Available`). A type is not an offer when it is deprecated, when the location does not list it, or when it is deprecated in that location (`locations[].deprecation`). A type that the location lists without a price is an offer with `Available: false`.

The older `datacenters[].server_types.available` list is not used.

## Volumes are protected against a delete

`EnsureVolume` turns on the delete protection of a new volume. `DeleteVolume` turns it off before the delete. A user who wants to delete a Salvo volume in the Hetzner console must turn the protection off there first.

`DeleteVolume` does not delete a volume that is attached to a server. It returns an error that says: delete the server first.

## Self-destruct

`SelfDestructSecrets` returns the full API token, because Hetzner has no identity for a server and no token that is limited to one server. The token can do everything in the project. This is the reason why the setup steps ask for a project that is only for Salvo.

The agent deletes its own server with `DELETE https://api.hetzner.cloud/v1/servers/<id>`, where `<id>` comes from `http://169.254.169.254/hetzner/v1/metadata/instance-id`. That call does not detach the volume first. Hetzner detaches it as part of the delete. The agent unmounts the volume before the call.

## What a start costs in time

Measured in December 2026 from the create call:

- The time until the kernel starts is Hetzner's. It was 17 to 23 seconds in one night and about 10 to 14 seconds on the next day. In that night it was about the same for Hetzner's own Ubuntu and for a snapshot, and for all sizes and locations that were tried.
- Its own Ubuntu needed 13 to 22 more seconds that night until SSH takes a login. Most of it is cloud-init (`cloud-init-local` alone takes 3 to 9 seconds) and the wait for the network. The boot script of `StockUserData` cuts 4 to 6 seconds off.
- Salvo's image, which boots without cloud-init and without a RAM disk, takes a login 4 to 6 seconds after the create call is done.
- A server can name a volume whose own create action still runs. So Salvo does not wait for a new volume.
- A snapshot can be taken from a server that runs.
- Addresses come back fast. A new server can get the address that another one had a minute ago.

Whole starts, measured from a small server in Helsinki with 25 ms to the test machines and 40 Mbit/s upwards, like a line at home. "Ready" is the event `ready`; a login with plain `ssh` worked 0.6 to 1.2 seconds later.

| | Runs | Median | Worst | The cloud makes the server | Boot | Salvo's own work |
| --- | --- | --- | --- | --- | --- | --- |
| First start, no image | 8 | 29.2 s | 38.8 s | 11 to 19 s | 14 to 17 s | 3 to 4 s |
| Later start | 5 | 18.6 s | 21.1 s | 9 to 14 s | 4 to 6 s | 1 to 2 s |
| First start of a new machine, with an image | 1 | 18.9 s | | 11 s | 5 s | 3 s |
| `salvo down` | 6 | 16.0 s | 17.4 s | | | |
| `salvo add`, until it is connected | 3 | 1.7 s | 1.7 s | | | |

The slow first start was at night, when Hetzner took 19 seconds to make the server. The tools were complete 76 seconds (cpx22) to 148 seconds (cx23) after a first start, and 36 seconds after the start of a new machine from the image.

One address in Nuremberg lost about half of all new connections, on four different servers. The packets never reached the servers. It is worth a try to delete a machine and start it again when SSH answers only sometimes.
