// SPDX-License-Identifier: Apache-2.0

package main

import "github.com/runlevel-six/familiar/tools/internal/denylist"

// The public-doc gate (M6 milestone 2): before Open PR publishes a design,
// it is checked against the site's denylist (internal/denylist). If a file is
// configured but can't be read, Open PR is refused: the gate fails closed.
type denylistT = denylist.List

func loadDenylist(file string) denylistT { return denylist.Load(file) }
