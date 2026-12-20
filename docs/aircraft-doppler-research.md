# Aircraft-Doppler acoustic geolocation: research notes

These notes cover the technique popularized by colsto's video
["I discovered a sound that leaks your exact location (and it's everywhere)"](https://youtube.com/watch?v=UytYrhYLOKI)
(2 November 2026), what independent projects have verified, and how it relates
to geohunt's audio stage.

## The claim

A recording made outdoors almost always contains the hum of passing aircraft,
often below the audible range of human attention but visible in a spectrogram.
Propellers and rotors emit a steady tone (roughly 70-300 Hz plus harmonics).
As the aircraft passes, the tone bends into an S-shaped Doppler curve. Public
ADS-B archives record where every transponder-equipped aircraft was each
second. Matching the observed curve against those tracks yields the
microphone's position - reported as about 100 m in the video, with a second
test locating the same place from one minute of audio when the recording time
was known. The author released no code; the figure is his own and has not been
independently confirmed.

## The physics

For a stationary listener and an aircraft whose range rate at emission time is
`Ṙ`:

```
f_observed = f0 / (1 + Ṙ/c)          c = speed of sound (~343 m/s)
```

- The flat ends of the curve give the speed, independently of `f0`:

  ```
  v = c · (f_hi − f_lo) / (f_hi + f_lo)
  ```

- The steepness at closest approach (CPA) gives the CPA slant distance:

  ```
  d = f0 · v² / (c · |slope at CPA|)
  ```

- Even when `v` and `d` trade off against each other on a short or faint
  curve, the combination `k = v²/d` is well determined. Searches can compare
  each candidate aircraft against `k` computed from its ADS-B ground speed.

A single pass constrains the listener to a band on either side of the flight
path (a mirror ambiguity). A second pass from another direction picks the
side; the time difference between the two events is fixed by the recording
itself and therefore survives an unknown clock offset.

## The pipeline described in the video

1. **Measure the Doppler curve** in a zoomed, whitened spectrogram; fit the
   speed and CPA slant distance of each flyover.
2. **Download historical ADS-B** (about 50 GB for one day over the continental
   US) and classify aircraft by ICAO type code to separate jets from
   propeller aircraft (unknown types are kept).
3. **Search a 200 m ground grid**: for each point, compute the closest point
   of approach, sound propagation delay and 3D slant distance using a digital
   elevation model (DEM).
4. **Funnel the candidates**: keep points where one aircraft was audible,
   then another exactly 920 s later; discard points where a third aircraft
   would have been audible during the otherwise silent gap.
5. **Model the exact curve** each surviving point would hear, using
   emission-time radial velocity interpolated from the real ADS-B track.
6. **Score** the modelled curves against the observed spectrogram with a
   locked two-event method: the CPA time and fundamental frequency may be
   corrected, but the purely physical time offset between the events is
   preserved.

The pipeline was repeated for a single one-minute clip with a known time, a
US-wide search, and again ranked the true location first.

## Independent implementations and results

- [AlanBacker/audio-flyover-geolocation](https://github.com/AlanBacker/audio-flyover-geolocation)
  (MIT): agent skill plus a tested Python pipeline; synthetic blind test landed
  46 m from the truth. Later real-world testing was much weaker.
- [digitalis-p/doppler-locate](https://github.com/digitalis-p/doppler-locate):
  reimplementation using adsb.lol data instead of Flightradar24. On the
  Oyster Bay challenge recording it ranked the truth first, 67 m from the
  camera; a 25 m heat map peaked 13 m away.
- [mjshiggins/dopplertrack](https://github.com/mjshiggins/dopplertrack),
  [1337isnot1337/DOPPLERGEIST](https://github.com/1337isnot1337/DOPPLERGEIST),
  [Bodila51/colsto-leak-and-mask](https://github.com/Bodila51/colsto-leak-and-mask),
  [Bortlesboat/aircraft-doppler-realworld-test](https://github.com/Bortlesboat/aircraft-doppler-realworld-test):
  more replications with mixed, honestly reported results.
- [AircraftWitness (arXiv 2611.08791)](https://arxiv.org/html/2611.08791): a
  pre-registered benchmark of how often this works. It places clear-pass
  clips within 1 km at only a handful of sites; the technique is real but
  far from universal.

The consensus from these projects: a clean, close propeller pass with a known
approximate time can place a recording to hundreds of metres; faint or
distant passes usually narrow it to a region or fail. Geometry (aircraft nearly
overhead) can make the location fundamentally ambiguous no matter how good
the audio is.

## Preventive measures discussed

- **High-pass filtering** does not help: the propeller band overlaps the
  human voice, so the curve survives filtering (and comes back when boosted).
- **Talking over the noise** does not mask it.
- **Phone-call compression and noise reduction** leave enough of the curve to
  detect it.
- What does help: cutting or re-recording the clip so the timing between two
  flyovers is broken, or stronger noise cancellation applied to the whole
  recording.

## Where geohunt stands

`internal/ingest/audio.go` extracts the audio track, tracks a dominant tone
through an FFT spectrogram and estimates the Doppler speed from the high/low
pitch ratio, plus the CPA distance from the curve's steepness.

`geohunt flyover` adds a first-stage search: it segments a recording into
flyover events, then for every 200 m grid position in a search box checks
which ADS-B tracks would have produced the measured CPA slant distance at the
measured time (including the sound's travel time). Positions are voted for by
each event, filtered by a silence constraint, and locally refined. On a
synthetic two-flyover recording it recovers the true area to within a few
hundred metres.

What it does **not** do yet is the exact scoring stage from the video: model
each candidate's full Doppler curve from interpolated emission-time ADS-B
velocity and compare it against the observed spectrogram with a locked
two-event clock. Terrain elevation (DEM) is also not applied. Both are natural
next steps; the measurement and candidate funnel are already in place.
