"""Makes this directory a package, so ``loose/`` below is a folder without
``__init__.py`` inside a package: a directory walk by pylint skips such a folder,
and the planted module there fails the gate unless pylint reads its file list.
"""
