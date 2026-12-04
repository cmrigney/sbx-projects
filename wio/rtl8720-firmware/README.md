# RTL8720 firmware 2.1.3-ftl

A patched build of Seeed's RTL8720 wireless firmware for the Wio Terminal that lets Bluetooth LE
bonding work.

## Why

Stock firmware [2.1.3](https://github.com/Seeed-Studio/seeed-ambd-firmware/releases/tag/v2.1.3)
(the latest release) never initialises the flash storage (FTL) that the Bluetooth stack uses for
bond keys. Every bond attempt fails with `SM_ERR_KEY_SAVE_FAILED` (status `0x5eb`). Many BLE
keyboards accept the connection but never send keystrokes to a host they aren't bonded with.

The fix adds one `ftl_init()` call before the stack starts, using Realtek's default AmebaD FTL
region (`0x102000`–`0x104FFF`, three 4 KB pages). The version string is changed to `2.1.3-ftl` so
you can tell which firmware is running. Nothing else changes, so Wi-Fi behaves as in 2.1.3.

## Contents

| Path | Description |
| --- | --- |
| `2.1.3-ftl/` | Flashable images: `km0_boot_all.bin`, `km4_boot_all.bin`, `km0_km4_image2.bin` |
| [2.1.3-ftl/LICENSE](2.1.3-ftl/LICENSE) | Seeed Studio’s upstream MIT license for the firmware |
| `seeed-ambd-firmware-ftl.patch` | The source change, against `seeed-ambd-firmware` v2.1.3 |

The two boot images are byte-identical to the stock 2.1.3 release. Only `km0_km4_image2.bin`
differs.

## Flashing

Flashing uses Seeed's [ambd_flash_tool](https://github.com/Seeed-Studio/ambd_flash_tool). The
tool temporarily replaces the sketch on the Wio Terminal's main chip with a USB-to-serial bridge,
so you need to re-upload your sketch afterwards.

1. Close anything using the Wio Terminal's serial port, such as the Arduino IDE's Serial Monitor.
2. Connect the Wio Terminal over USB and switch it on.
3. Get the tool:

   ```sh
   git clone https://github.com/Seeed-Studio/ambd_flash_tool
   cd ambd_flash_tool
   ```

4. Flash the patched images, passing the absolute path to the `2.1.3-ftl` folder:

   macOS / Linux:

   ```sh
   python3 -m pip install -r requirements.txt   # pyserial, click, colorama
   python3 ambd_flash_tool.py flash -d /path/to/rtl8720-firmware/2.1.3-ftl
   ```

   Windows (PowerShell):

   ```powershell
   .\ambd_flash_tool.exe flash -d C:\path\to\rtl8720-firmware\2.1.3-ftl
   ```

   It should finish with `All images are sent successfully!` and `Success!`. If the board isn't
   found, slide the power switch down twice quickly to enter bootloader mode, then run the
   command again.

5. Re-upload your sketch (for example `BleKeyboard`) from the Arduino IDE.

If this is the first time you've replaced the factory firmware, run
`python3 ambd_flash_tool.py erase` before flashing, as described in Seeed's
[Network Overview](https://wiki.seeedstudio.com/Wio-Terminal-Network-Overview/) guide.

## Checking the version

`rpc_system_version()` from `Seeed_Arduino_rpcUnified` returns the firmware version:

```cpp
Serial.println(rpc_system_version());  // "2.1.3-ftl"
```

`BleKeyboard` prints this at startup and warns if it finds stock firmware.

## Restoring stock firmware

`ambd_flash_tool` bundles the stock 2.1.3 images. Run `flash` without `-d`:

```sh
python3 ambd_flash_tool.py flash
```

## Rebuilding from source

Only needed if you want to change the firmware. These steps follow
[seeed-ambd-firmware](https://github.com/Seeed-Studio/seeed-ambd-firmware)'s README.

1. Install Realtek's AmebaD core 3.0.5 with `arduino-cli`, then replace it with Seeed's fork:

   ```sh
   arduino-cli config add board_manager.additional_urls \
     https://files.seeedstudio.com/arduino/package_realtek.com_amebad_index.json
   arduino-cli core update-index
   arduino-cli core install realtek:AmebaD@3.0.5
   CORE=$(arduino-cli config get directories.data)/packages/realtek/hardware/AmebaD/3.0.5
   rm -rf "$CORE"
   git clone https://github.com/Seeed-Studio/ArduinoCore-ambd "$CORE"
   ```

2. Get the source at v2.1.3 and apply the patch:

   ```sh
   git clone https://github.com/Seeed-Studio/seeed-ambd-firmware
   cd seeed-ambd-firmware
   git checkout v2.1.3
   git apply /path/to/rtl8720-firmware/seeed-ambd-firmware-ftl.patch
   ```

3. Build:

   ```sh
   ./arduino-build.sh --build
   ```

   The images are written to the Realtek tools folder rather than the sketch folder:
   `km0_km4_image2.bin` and `km4_boot_all.bin` in
   `<arduino data>/packages/realtek/tools/ameba_d_tools/1.0.4/`, and `km0_boot_all.bin` in its
   `bsp/image/` subfolder. Copy all three into one folder and flash it as above.
