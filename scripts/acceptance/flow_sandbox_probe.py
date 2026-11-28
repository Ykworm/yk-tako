#!/usr/bin/env python3
import os
import runpy

runpy.run_path(os.path.join(os.path.dirname(__file__), "..", "..", "yk-tako-eino", "internal", "runengine", "flow_sandbox_probe.py"), run_name="__main__")
