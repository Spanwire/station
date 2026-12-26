# spanwire.station

An Ansible collection with one role, [`station`](roles/station/README.md): it sets up a [Spanwire station](https://docs.spanwire.app/stations/) on Debian, Ubuntu and macOS.

```sh
ansible-galaxy collection install 'git+https://github.com/Spanwire/station.git#/ansible/'
```

Add `,v1.2.3` at the end for the role as it was at one release of the station, and `--force` to replace the one you have. In a `requirements.yml`:

```yaml
collections:
  - name: https://github.com/Spanwire/station.git#/ansible/
    type: git
    version: main # or a release's tag
```

It needs ansible-core 2.18 or newer, and brings `community.general` for Homebrew. It is not on Ansible Galaxy.

To register a station, set either `station_set_up_key` — one [set-up key](https://docs.spanwire.app/stations/install/#set-up-many-servers-with-one-key) for many machines, made under Stations, Set up a station — or `station_token`, one token per machine from Stations, Add station. A new station takes one of the two, not both.
