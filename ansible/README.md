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
