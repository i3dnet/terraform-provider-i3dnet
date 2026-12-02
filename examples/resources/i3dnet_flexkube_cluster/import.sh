# Import a cluster created in the console by its UUID. The min_*_version floors
# import as null, so an imported cluster plans no upgrade.
terraform import i3dnet_flexkube_cluster.example 3f2a5c1e-8b7d-4e2a-9c1f-0a1b2c3d4e5f
