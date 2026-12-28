# 0002: A Google service account with admin roles, without domain-wide delegation

Date: December 28, 2026. Status: accepted, to be confirmed on a test tenant (issue #24).

## Question

Does a custom admin role that is assigned directly to a service account cover every call of the Google connector? With domain-wide delegation, the service account acts as a person. Its key could then be used to act as anyone in the domain, within the scopes that were delegated.

## Decision

The service account signs in as itself and holds two custom admin roles. Enrollwright never acts on behalf of a person, so domain-wide delegation stays off.

| Role | Applies to | Privileges |
| --- | --- | --- |
| Enrollwright Reader | Whole organization | Users: Read. Organizational Units: Read. Groups: Read and Update |
| Enrollwright Writer | The managed OUs | Users: Create and Update. Organizational Units: Create |

## What Google's documentation says

- A service account can hold [any prebuilt or custom role except Super Admin](https://support.google.com/a/answer/9807615?hl=en).
- If admin roles are enough, [there is no need for domain-wide delegation](https://static.googleusercontent.com/media/www.google.com/en//support/enterprise/static/gapps/docs/admin/en/gapps_workspace/Google%20Workspace%20APIs%20-%20Authentication%20Best%20Practices.pdf).
- The Users and Organizational Units privileges [can be limited to an OU](https://knowledge.workspace.google.com/admin/users/create-an-admin-role-for-an-organizational-unit). [The Groups privilege can't](https://knowledge.workspace.google.com/admin/users/administrator-privilege-definitions).
- Only a super admin can [change another admin's settings](https://knowledge.workspace.google.com/admin/users/administrator-privilege-definitions).

[GAM](https://github.com/GAM-team/GAM/wiki/Using-GAM7-with-a-delegated-admin-service-account), a widely used admin tool, can work the same way. Its guide says that the customer ID must then be given, because `my_customer` doesn't work.

## Not confirmed

No page lists the calls one by one. Issue #24 must prove these on a test tenant:

- The two roles cover every call, and the Reader role shows `isAdmin` and `isDelegatedAdmin`.
- Google refuses a request that can't succeed with 403 if the permission is missing. `target check google` relies on it.
- Google refuses to create an OU under a missing parent. The connector checks this first anyway.
- The groups of a user and the members of a group give the same answer.
- How long changes take to show, and whether other users can see the custom external IDs.

## Consequences

- The key can't be used to read mail or files, or to act as a person.
- The key could change the members of any group, because Google can't limit that. The connector asks only for scopes that read groups and change their members, not for the one that edits or deletes groups.
- A district must create two roles and assign both.
