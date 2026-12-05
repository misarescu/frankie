# frankie-previews

Frankie's light previews on Kapsule (M20.1, D266): `previews/` is a copy of
`deploy/flux/frankie-previews` on main. Frankie's flux-preview driver commits
`previews/inputs.yaml`; frankie-cd applies this directory only as the restricted
accounts in namespace `frankie-previews`. Change the template on main, then copy
it here.
