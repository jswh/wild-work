import os
import sys

_here = os.path.dirname(__file__)
sys.path.insert(0, _here)  # device-client/ → import wwdevice
sys.path.insert(0, os.path.join(_here, "tests"))  # tests/ → import _support
