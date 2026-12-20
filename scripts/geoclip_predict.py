#!/usr/bin/env python3
"""Run GeoCLIP on one image and print JSON that geohunt understands.

Usage:
    python3 scripts/geoclip_predict.py <image> [top_k]

Install it first (PyTorch and the model weights are a multi-GB download):
    python3 -m pip install geoclip

Then let geohunt use it as an independent ML opinion:
    geohunt scan photo.jpg --predictor-cmd "python3 scripts/geoclip_predict.py"
"""

import json
import sys


def main() -> int:
    if len(sys.argv) < 2:
        print("usage: geoclip_predict.py <image> [top_k]", file=sys.stderr)
        return 2
    image_path = sys.argv[1]
    top_k = int(sys.argv[2]) if len(sys.argv) > 2 else 5

    from geoclip import GeoCLIP

    model = GeoCLIP()
    gps, scores = model.predict(image_path, top_k=top_k)

    predictions = []
    for (lat, lon), score in zip(gps, scores):
        predictions.append(
            {
                "lat": float(lat),
                "lng": float(lon),
                "confidence": float(score),
                "label": "GeoCLIP",
            }
        )
    print(json.dumps({"predictions": predictions}))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
