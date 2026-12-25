"""Draws every OneMem brand asset. Run: python brand/build.py

The SVG files need only this script. The PNG copies need ImageMagick ("magick")
and, for the two social images, the fonts Segoe UI and Cascadia Mono.
"""

import math
import pathlib
import subprocess

ROOT = pathlib.Path(__file__).parent
LOGO, PNG, SOCIAL = ROOT / "logo", ROOT / "logo" / "png", ROOT / "social"
INK, PAPER, SIGNAL, ASH = "#0B0F14", "#F4F2EC", "#C9F14F", "#8794A3"


def point(angle, radius=23.0):
    a = math.radians(angle)
    return f"{32 + radius * math.cos(a):.2f} {32 - radius * math.sin(a):.2f}"


def mark(rail, ring):
    """Three arcs around one rail, on a 64 by 64 grid."""
    arcs = "".join(
        f"M{point(start)}A23 23 0 0 0 {point(start + 80)}" for start in (110, 230, 350)
    )
    return (
        f'<path d="{arcs}" fill="none" stroke="{ring}" stroke-width="9" stroke-linecap="round"/>'
        f'<path d="M32 24V40" fill="none" stroke="{rail}" stroke-width="9" stroke-linecap="round"/>'
    )


def compact(rail, ring):
    """A closed ring for 24 px and below, where the gaps would blur."""
    return (
        f'<circle cx="32" cy="32" r="24" fill="none" stroke="{ring}" stroke-width="11"/>'
        f'<path d="M32 26V38" fill="none" stroke="{rail}" stroke-width="11" stroke-linecap="round"/>'
    )


def wordmark(one, mem):
    """Lower-case letters as strokes: x-height 80, stroke 17, 712 by 97 units."""

    def e(x):
        return f"M{x} 62h80A40 40 0 1 0 {x + 58.2:.1f} 95.6"

    def m(x):
        return (
            f"M{x} 100V34a14 14 0 0 1 14-14h20a14 14 0 0 1 14 14a14 14 0 0 1 14-14h20"
            f"a14 14 0 0 1 14 14v66M{x + 48} 34v66"
        )

    o = "M88.5 60A40 40 0 1 0 8.5 60A40 40 0 1 0 88.5 60Z"
    n = "M131.5 100V34a14 14 0 0 1 14-14h20a14 14 0 0 1 14 14v66"
    style = 'fill="none" stroke-width="17" stroke-linecap="round" stroke-linejoin="round"'
    return (
        f'<path d="{o}{n}{e(222.5)}" stroke="{one}" {style}/>'
        f'<path d="{m(345.5)}{e(484.5)}{m(607.5)}" stroke="{mem}" {style}/>'
    )


def lockup(one, mem, rail, ring):
    return (
        f'<g transform="translate(8,8)">{mark(rail, ring)}</g>'
        f'<g transform="translate(92,16.6) scale(0.39)">{wordmark(one, mem)}</g>'
    )


def svg(width, height, title, body):
    return (
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{width}" height="{height}" '
        f'viewBox="0 0 {width} {height}" role="img"><title>{title}</title>{body}</svg>\n'
    )


def text(x, y, size, fill, value, family="Segoe UI, Inter, sans-serif", weight=400, spacing=0):
    return (
        f'<text x="{x}" y="{y}" font-family="{family}" font-size="{size}" font-weight="{weight}" '
        f'letter-spacing="{spacing}" fill="{fill}">{value}</text>'
    )


def social(width, height, scale, left, top, title_size, gap):
    mono = "Cascadia Mono, monospace"
    y = top + 80 * scale + gap
    return svg(width, height, "OneMem: one memory for every agent", "".join([
        f'<rect width="{width}" height="{height}" fill="{INK}"/>',
        f'<g transform="translate({left - 8 * scale:.1f},{top}) scale({scale})">{lockup(PAPER, SIGNAL, PAPER, SIGNAL)}</g>',
        text(left, y, title_size, PAPER, "One memory for every agent.", weight=600),
        text(left, y + title_size * 1.15, title_size * 0.42, SIGNAL, "SELF-HOSTED · POSTGRESQL · MCP · HTTP · SDK", mono, spacing=1.5),
        text(left, y + title_size * 1.95, title_size * 0.42, ASH, "facts, decisions, habits, profile, skills, procedures", mono),
    ]))


def tile(fill, body):
    return f'<rect width="128" height="128" rx="28" fill="{fill}"/><g transform="translate(16,16) scale(1.5)">{body}</g>'


FILES = {
    LOGO / "onemem-mark.svg": svg(64, 64, "OneMem", mark(INK, INK)),
    LOGO / "onemem-mark-inverse.svg": svg(64, 64, "OneMem", mark(PAPER, PAPER)),
    LOGO / "onemem-mark-signal.svg": svg(64, 64, "OneMem", mark(PAPER, SIGNAL)),
    LOGO / "onemem-mark-compact.svg": svg(64, 64, "OneMem", compact(INK, INK)),
    LOGO / "onemem-mark-compact-inverse.svg": svg(64, 64, "OneMem", compact(PAPER, SIGNAL)),
    LOGO / "onemem-lockup.svg": svg(378, 80, "OneMem", lockup(INK, INK, INK, INK)),
    LOGO / "onemem-lockup-inverse.svg": svg(378, 80, "OneMem", lockup(PAPER, SIGNAL, PAPER, SIGNAL)),
    LOGO / "onemem-wordmark.svg": svg(712, 120, "OneMem", wordmark(INK, INK)),
    LOGO / "onemem-wordmark-inverse.svg": svg(712, 120, "OneMem", wordmark(PAPER, SIGNAL)),
    LOGO / "onemem-app-icon.svg": svg(128, 128, "OneMem", tile(INK, mark(PAPER, SIGNAL))),
    LOGO / "onemem-app-icon-light.svg": svg(128, 128, "OneMem", tile(PAPER, mark(INK, INK))),
    SOCIAL / "github-social-1280x640.svg": social(1280, 640, 2.0, 96, 130, 60, 130),
    SOCIAL / "readme-banner-1200x300.svg": social(1200, 300, 0.95, 64, 36, 36, 62),
}

# Width in pixels of each raster copy. Both sides scale together.
RASTERS = {
    "onemem-app-icon": (512, 128),
    "onemem-app-icon-light": (512,),
    "onemem-lockup": (800,),
    "onemem-lockup-inverse": (800,),
    "onemem-mark": (512, 64),
    "onemem-mark-inverse": (512,),
    "onemem-mark-compact": (32, 16),
}


def raster(source, target, width, native):
    density = 96 * width / native * 2
    subprocess.run(
        ["magick", "-background", "none", "-density", f"{density:.2f}", str(source),
         "-resize", f"{width}x", "-strip", str(target)],
        check=True,
    )


def main():
    PNG.mkdir(parents=True, exist_ok=True)
    SOCIAL.mkdir(parents=True, exist_ok=True)
    for path, body in FILES.items():
        path.write_text(body, encoding="utf-8", newline="\n")
    for name, widths in RASTERS.items():
        native = 378 if "lockup" in name else 128 if "icon" in name else 64
        for width in widths:
            raster(LOGO / f"{name}.svg", PNG / f"{name}-{width}.png", width, native)
    for path in (p for p in FILES if p.parent == SOCIAL):
        width = int(path.stem.rsplit("-", 1)[1].split("x")[0])
        raster(path, path.with_suffix(".png"), width, width)


if __name__ == "__main__":
    main()
