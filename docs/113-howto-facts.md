---
id: howto-facts
title: 'Leverage playbook facts'
---

# Leverage playbook facts

Strangsible stores the Ansible facts each host reports during a run and can
inject them into subsequent runs via `external_facts`, so playbooks can reuse
what earlier runs learned (hardware sizes, custom values, service lists) without
re-querying hosts.

## How facts are stored

- Any task result returning `ansible_facts` is captured (Gathering Facts,
  `set_fact`, and fact-returning modules) and merged per host for the run.
- Strangsible keeps the latest snapshot per host; runs that return no facts
  leave the previous snapshot intact.
- View stored facts in the UI under the host's **Ansible Facts** tab, or via
  `GET /api/v1/projects/{project}/hosts`.

## Share facts across runs

Enable `external_facts: true` on a playbook in `.strangsible.yml` (see
[.strangsible.yml reference](./204-reference-strangsible-yml.md)):

```yaml
playbooks:
  - name: distribute
    playbook: distribute.yml
    inventory: inventory/web.yml
    external_facts: true
```

At run start, Strangsible injects the latest stored facts of every host in the
same project as a single `external_fact` dict keyed by host name:

```yaml
external_fact:
  web1:
    ansible_processor_vcpus: 8
  web2:
    ansible_processor_vcpus: 4
```

Read another host's fact as `{{ external_fact.web1.ansible_processor_vcpus }}`
or `external_fact[item]` in a loop.

> [!NOTE]
> `external_fact` is a snapshot taken at run start—facts gathered mid-run are
> not included, and hosts without stored facts are omitted.

## Example: weighted load balancing

One playbook gathers CPU counts; a second playbook reads them to split work
proportionally.

`.strangsible.yml`:

```yaml
playbooks:
  - name: gather
    playbook: gather-facts.yml
    inventory: inventory/web.yml
    schedule: '@daily'

  - name: distribute
    playbook: distribute.yml
    inventory: inventory/web.yml
    external_facts: true
    schedule: '@every 6h'
```

`distribute.yml`:

```yaml
- name: Weight work by capacity
  hosts: localhost
  connection: local
  gather_facts: false
  vars:
    units: 24
  tasks:
    - name: Collect each web host's capacity
      ansible.builtin.set_fact:
        capacity: >-
          {{ capacity | default({}) |
             combine({item: external_fact[item].ansible_processor_vcpus | default(1)}) }}
      loop: '{{ groups.web }}'

    - name: Split the work proportionally
      ansible.builtin.debug:
        msg: >-
          {{ item }} gets
          {{ (units * capacity[item] / (capacity.values() | sum)) | round(1) }}
          of {{ units }} units
      loop: '{{ groups.web }}'
```

## Example: custom facts across hosts

`set_fact` values are stored alongside gathered facts, so one host can publish
custom data for another playbook to consume:

```yaml
# publish-vhosts.yml
- name: Publish the vhost list
  hosts: web1
  tasks:
    - name: Record the vhosts served by this host
      ansible.builtin.set_fact:
        vhost_names:
          - app1.example.com
          - app2.example.com
```

```yaml
# monitor-vhosts.yml (with external_facts: true in .strangsible.yml)
- name: Point monitoring at the web vhosts
  hosts: monitor
  tasks:
    - name: Add a check per vhost
      ansible.builtin.debug:
        msg: 'monitor {{ item }} served by web1'
      loop: "{{ (external_fact | default({})).get('web1', {}).get('vhost_names', []) }}"
```

## Guarding against missing facts

If no host has stored facts yet, `external_fact` is absent. Guard reads with
`default`:

```yaml
{{ external_fact.web1.ansible_processor_vcpus | default(1) }}
{{ external_fact[item].vhost_names | default([]) }}
{{ (external_fact | default({})).get('web1', {}).get('vhost_names', []) }}
```

## Next steps

- [.strangsible.yml reference](./204-reference-strangsible-yml.md) — `external_facts` and other playbook options.
- [Manage secrets](./112-howto-secrets.md) — store credentials as secrets, never in facts.
