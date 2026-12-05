# A LiveKit SFU next to Lattice, for MatrixRTC calling.
#
# This directory is the whole of what "provide the LiveKit instance" means: a config file whose
# `keys:` entry is the pair Lattice signs with, a webhook pointing back at Lattice, and the ports a
# firewall has to let through. There is no JWT sidecar here on purpose — MSC4195 made the token
# endpoints homeserver endpoints, so the service that used to sit between Synapse and LiveKit has
# no job left.
#
# Secrets: none of these files hold one. Generate the pair, put the secret in the environment of
# both containers, and never commit either.
#
#   KEY_ID=API$(openssl rand -hex 6)
#   SECRET=$(openssl rand -hex 24)
