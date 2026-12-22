# 0001: New AGPL project, PowerSchool first

Date: December 22, 2026. Status: accepted.

## Decisions

1. **Enrollwright is a new project.** Chalk and IDBridge overlap with it. They were compared from their public listings only, not tried hands-on.
2. **The license is AGPL-3.0-or-later.** Anyone who changes Enrollwright and runs it as a network service must offer their users the source.
3. **PowerSchool is the first SIS.** The project owner chose it for its market share. Infinite Campus and Skyward presets come after version 1.0. Any SIS that exports OneRoster files, or a CSV with a custom mapping, can work before then.
4. **The name is Enrollwright**, from enrollment and "wright", a builder. A search on December 22, 2026 found no exact match among US trademarks, GitHub, npm or PyPI. This was not a legal clearance.

## Consequences

- The dashboard needs a link to the exact source of the running version.
- Dependencies must have licenses compatible with the AGPL 3.0. CI checks this.
- Contributors keep their copyright and sign off commits (Developer Certificate of Origin). Offering Enrollwright under other terms later would need every contributor's permission.
- There is no pilot district yet. The PowerSchool preset is experimental until a real export confirms it.
