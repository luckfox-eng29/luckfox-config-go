/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"luckfox-config/internal/backup"
	"luckfox-config/internal/board"
	"luckfox-config/internal/config"
	"luckfox-config/internal/ota"
	"luckfox-config/internal/peripheral"
	"luckfox-config/internal/timesync"
	"luckfox-config/internal/tui"
	"luckfox-config/internal/version"
)

// registerPeripheralCommands adds all peripheral subcommands to root.
func registerPeripheralCommands(root *cobra.Command) {
	root.AddCommand(
		cmdPWM(),
		cmdUART(),
		cmdI2C(),
		cmdSPI(),
		cmdCAN(),
		cmd4G(),
		cmdGetCSIUnite(),
		cmdSetCSIUnite(),
		cmdTimeSync(),
		cmdBackup(),
	)
}

// ─── CSI ──────────────────────────────────────────────────────────────────────

// cmdGetCSIUnite reports the CSI unite mode stored in the boot partition DTB.
// The value is read from the running device tree (/proc/device-tree), not from
// the config store.
// Kept top-level for compatibility with the legacy shell subcommand.
func cmdGetCSIUnite() *cobra.Command {
	return &cobra.Command{
		Use:     "get_csi_unite",
		Short:   "Print CSI unite mode from the boot DTB (0 = standard, 1 = 3840x2160)",
		Example: `  luckfox-config get_csi_unite`,
		Args:    cobra.NoArgs,
		// RunE errors should not dump the usage block.
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			p, err := appCtx.Registry.Get("csi")
			if err != nil {
				return fmt.Errorf("CSI is not supported on this board")
			}

			unite := p.(*peripheral.CSI).UniteEnabled()
			fmt.Println(unite)
			return nil
		},
	}
}

// cmdSetCSIUnite writes the CSI unite mode into the boot partition DTB and
// enables CSI. A reboot is required for the change to take effect.
// Kept top-level for compatibility with the legacy shell subcommand.
func cmdSetCSIUnite() *cobra.Command {
	return &cobra.Command{
		Use:   "set_csi_unite <0|1>",
		Short: "Set CSI unite mode in the boot DTB (0 = standard, 1 = 3840x2160)",
		Long: `Set CSI unite mode in the boot partition DTB and enable CSI.

  0  standard mode
  1  unite mode (3840x2160)

A reboot is required for the change to take effect.`,
		Example: `  luckfox-config set_csi_unite 1`,
		Args:    cobra.ExactArgs(1),
		// RunE errors should not dump the usage block.
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			var unite bool
			switch args[0] {
			case "0":
				unite = false
			case "1":
				unite = true
			default:
				return fmt.Errorf("value must be 0 or 1, got %q", args[0])
			}

			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			p, err := appCtx.Registry.Get("csi")
			if err != nil {
				return fmt.Errorf("CSI is not supported on this board")
			}

			csi := p.(*peripheral.CSI)
			csi.SetUnite(unite)
			if err := csi.Enable(context.Background()); err != nil {
				return err
			}

			fmt.Printf("CSI unite set to %s. Reboot required.\n", args[0])
			return nil
		},
	}
}

// ─── Backup ───────────────────────────────────────────────────────────────────

func cmdTimeSync() *cobra.Command {
	var server string
	cmd := &cobra.Command{
		Use:          "timesync",
		Short:        "Sync the system clock from an NTP server",
		Example:      `  luckfox-config timesync`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			res, err := timesync.Sync(server)
			if err != nil {
				return err
			}
			fmt.Printf("Synced with %s: %s (rtt %s)\n",
				res.Server, res.Time.Format("2006-01-02 15:04:05 MST"), res.RTT.Round(time.Millisecond))
			return nil
		},
	}
	cmd.Flags().StringVarP(&server, "server", "s", "", "NTP server to query (default: built-in server list)")
	return cmd
}

func cmdBackup() *cobra.Command {
	return &cobra.Command{
		Use:   "backup <local|usb|sd>",
		Short: "Backup the root filesystem to an ext4 image",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			var media backup.MediaClass
			switch args[0] {
			case "local":
				media = backup.Local
			case "usb":
				media = backup.USBDisk
			case "sd":
				media = backup.SDCard
			default:
				return fmt.Errorf("invalid media class: %s", args[0])
			}

			progressChan := make(chan backup.Progress)
			go func() {
				for p := range progressChan {
					fmt.Printf("[%d%%] %s\n", p.Percentage, p.Message)
				}
			}()

			root, err := backup.RootPartition()
			if err != nil {
				return err
			}
			if root.FSType != "ext4" {
				return fmt.Errorf("root filesystem is not ext4 (found: %q)", root.FSType)
			}

			return backup.FilesystemBackup(root.Path, root.Name, media, progressChan)
		},
	}
}

// pinModuleFor returns the config module that stores a raw GPIO pin's state: the
// module of the board's GPIO peripheral when the pin diagram exposes the pin,
// otherwise the canonical GPIO name. Pins the diagram does not expose still get
// a module so the boot-time load can replay them.
func pinModuleFor(appCtx *tui.AppContext, gpio int) string {
	if g := boardGPIOFor(appCtx, gpio); g != nil {
		return g.ConfigModule()
	}
	return board.RawGPIOToPin(gpio).String()
}

// savePinKey records one pin setting so the boot-time load re-applies it.
func savePinKey(appCtx *tui.AppContext, gpio int, key, value string) error {
	return peripheral.SavePinSetting(appCtx.Cfg, pinModuleFor(appCtx, gpio), key, value)
}

func runGPIOPull(pinArgs []string, modeStr string) error {
	var mode peripheral.PullMode
	switch modeStr {
	case "none":
		mode = peripheral.PullNone
	case "up":
		mode = peripheral.PullUp
	case "down":
		mode = peripheral.PullDown
	default:
		return fmt.Errorf("pull mode must be none, up, or down")
	}

	appCtx, cleanup, err := quickInit()
	if err != nil {
		return err
	}
	defer cleanup()

	raw, name, err := gpioSpec(appCtx, pinArgs)
	if err != nil {
		return err
	}
	if err := validateGPIOPin(appCtx, raw); err != nil {
		return err
	}

	if err := peripheral.SetPull(appCtx.Board.ChipInstance, raw, mode); err != nil {
		return err
	}
	if err := savePinKey(appCtx, raw, "PULL", modeStr); err != nil {
		return err
	}
	fmt.Printf("%s pull set to %s\n", name, modeStr)
	return nil
}

func runGPIODrive(pinArgs []string, levelStr string) error {
	level, err := strconv.Atoi(levelStr)
	if err != nil || level < 0 || level > 5 {
		return fmt.Errorf("drive level must be 0-5, got %q", levelStr)
	}

	appCtx, cleanup, err := quickInit()
	if err != nil {
		return err
	}
	defer cleanup()

	raw, name, err := gpioSpec(appCtx, pinArgs)
	if err != nil {
		return err
	}
	if err := validateGPIOPin(appCtx, raw); err != nil {
		return err
	}

	if err := peripheral.SetDriveStrength(appCtx.Board.ChipInstance, raw, level); err != nil {
		return err
	}
	if err := savePinKey(appCtx, raw, "DRIVE", strconv.Itoa(level)); err != nil {
		return err
	}
	fmt.Printf("%s drive strength set to level %d\n", name, level)
	return nil
}

func runGPIOMode(pinArgs []string, modeStr string) error {
	mode, err := strconv.Atoi(modeStr)
	if err != nil || mode < 0 {
		return fmt.Errorf("mode must be a non-negative integer, got %q", modeStr)
	}
	appCtx, cleanup, err := quickInit()
	if err != nil {
		return err
	}
	defer cleanup()

	raw, name, err := gpioSpec(appCtx, pinArgs)
	if err != nil {
		return err
	}
	if err := validateGPIOPin(appCtx, raw); err != nil {
		return err
	}

	if err := peripheral.SetPinMode(appCtx.Board.ChipInstance, raw, mode); err != nil {
		return err
	}
	if err := savePinKey(appCtx, raw, "MODE", strconv.Itoa(mode)); err != nil {
		return err
	}
	fmt.Printf("%s iomux mode set to %d\n", name, mode)
	return nil
}

// ─── PWM ─────────────────────────────────────────────────────────────────────

func cmdPWM() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pwm",
		Short: "PWM channel configuration",
	}
	cmd.AddCommand(cmdPWMEnable(), cmdPWMDisable())
	return cmd
}

func cmdPWMEnable() *cobra.Command {
	var pin, mux int
	c := &cobra.Command{
		Use:   "enable <controller> <channel>",
		Short: "Enable a PWM channel",
		Example: `  luckfox-config pwm enable 0 2 --pin 5   # PWM0 ch2 on RM_IO5 (RK3506)
  luckfox-config pwm enable 1 0 --pin 8   # PWM1 ch0 on RM_IO8 (RK3506)
  luckfox-config pwm enable 0 5 --mux 1   # fixed-mux boards (RV1106/RV1126B)`,
		Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			ctrl, ch, err := parsePWMArgs(args)
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			label := fmt.Sprintf("PWM%d channel %d", ctrl, ch)
			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				if pin < 0 || pin > 31 {
					return fmt.Errorf("--pin must be 0-31")
				}
				p, err = appCtx.Registry.Get(fmt.Sprintf("pwm%d_ch%d", ctrl, ch))
			} else {
				if pin >= 0 {
					return fmt.Errorf("--pin is only valid on RM_IO boards (RK3506), use --mux on this board")
				}
				prefix := pwmMuxPrefix(appCtx.Board.PinctrlNaming, ctrl, ch)
				p, err = pickMuxPeripheral(appCtx.Registry, label, prefix, mux)
			}
			if err != nil {
				return err
			}
			pw := p.(*peripheral.PWM)
			if pw.SystemReserved() {
				return fmt.Errorf("%s is enabled by the base device tree and cannot be claimed or released at runtime (RK3506 pwm teardown bug); change the pwm node in the board device tree instead", p.ID())
			}
			if rmio {
				pw.SetPin(pin)
			}
			if err := p.Enable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("PWM%d channel %d enabled on RM_IO%d\n", ctrl, ch, pin)
			} else {
				fmt.Printf("%s enabled (%s)\n", label, muxTag(p.ID()))
			}
			return nil
		},
	}
	c.Flags().IntVar(&pin, "pin", -1, "RM_IO pin number (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	return c
}

func cmdPWMDisable() *cobra.Command {
	var mux int
	c := &cobra.Command{
		Use:     "disable <controller> <channel>",
		Short:   "Disable a PWM channel",
		Example: `  luckfox-config pwm disable 0 2`,
		Args:    cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			ctrl, ch, err := parsePWMArgs(args)
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			label := fmt.Sprintf("PWM%d channel %d", ctrl, ch)
			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				p, err = appCtx.Registry.Get(fmt.Sprintf("pwm%d_ch%d", ctrl, ch))
			} else {
				prefix := pwmMuxPrefix(appCtx.Board.PinctrlNaming, ctrl, ch)
				p, err = pickMuxPeripheral(appCtx.Registry, label, prefix, mux)
			}
			if err != nil {
				return err
			}
			if err := p.Disable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("%s disabled\n", label)
				fmt.Println("note: RK3506 keeps the pwm controller alive until reboot (kernel pwmchip teardown bug), so the channel is released on the next boot")
			} else {
				fmt.Printf("%s disabled (%s)\n", label, muxTag(p.ID()))
			}
			return nil
		},
	}
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	return c
}

func parsePWMArgs(args []string) (ctrl, ch int, err error) {
	ctrl, err = strconv.Atoi(args[0])
	if err != nil || ctrl < 0 || ctrl > 3 {
		return 0, 0, fmt.Errorf("controller must be 0-3, got %q", args[0])
	}
	ch, err = strconv.Atoi(args[1])
	if err != nil || ch < 0 || ch > 11 {
		return 0, 0, fmt.Errorf("channel must be 0-11, got %q", args[1])
	}
	return ctrl, ch, nil
}

// ─── UART ────────────────────────────────────────────────────────────────────

func cmdUART() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "uart",
		Short: "UART serial configuration",
	}
	cmd.AddCommand(cmdUARTEnable(), cmdUARTDisable())
	return cmd
}

func cmdUARTEnable() *cobra.Command {
	var tx, rx, mux int
	c := &cobra.Command{
		Use:   "enable <N>",
		Short: "Enable a UART (N = 0-7)",
		Example: `  luckfox-config uart enable 1 --tx 5 --rx 6   # RM_IO boards (RK3506)
  luckfox-config uart enable 3 --mux 0         # fixed-mux boards (RV1106/RV1126B)`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			n, err := parsePeriphNum(args[0], 0, 7, "UART")
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				if err := validatePin("--tx", tx); err != nil {
					return err
				}
				if err := validatePin("--rx", rx); err != nil {
					return err
				}
				p, err = appCtx.Registry.Get(fmt.Sprintf("uart%d", n))
			} else {
				if tx >= 0 || rx >= 0 {
					return fmt.Errorf("--tx/--rx are only valid on RM_IO boards (RK3506), use --mux on this board")
				}
				p, err = pickMuxPeripheral(appCtx.Registry, fmt.Sprintf("UART%d", n), fmt.Sprintf("uart%dm", n), mux)
			}
			if err != nil {
				return err
			}
			if rmio {
				p.(*peripheral.UART).SetPins(tx, rx)
			}
			if err := p.Enable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("UART%d enabled: TX=RM_IO%d RX=RM_IO%d\n", n, tx, rx)
			} else {
				fmt.Printf("UART%d enabled (%s)\n", n, muxTag(p.ID()))
			}
			return nil
		},
	}
	c.Flags().IntVar(&tx, "tx", -1, "TX RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&rx, "rx", -1, "RX RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	return c
}

func cmdUARTDisable() *cobra.Command {
	return makeDisableCmd("uart", 0, 7, "UART")
}

// ─── I2C ─────────────────────────────────────────────────────────────────────

func cmdI2C() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "i2c",
		Short: "I2C bus configuration",
	}
	cmd.AddCommand(cmdI2CEnable(), cmdI2CDisable())
	return cmd
}

func cmdI2CEnable() *cobra.Command {
	var sda, scl, speed, mux int
	c := &cobra.Command{
		Use:   "enable <N>",
		Short: "Enable an I2C bus (N = 0-5)",
		Example: `  luckfox-config i2c enable 0 --sda 0 --scl 1  # RK3506 RM_IO boards
  luckfox-config i2c enable 1 --sda 2 --scl 3 --speed 400000
  luckfox-config i2c enable 3 --mux 1                     # fixed-mux boards`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			n, err := parsePeriphNum(args[0], 0, 5, "I2C")
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				if err := validatePin("--sda", sda); err != nil {
					return err
				}
				if err := validatePin("--scl", scl); err != nil {
					return err
				}
				p, err = appCtx.Registry.Get(fmt.Sprintf("i2c%d", n))
			} else {
				if sda >= 0 || scl >= 0 {
					return fmt.Errorf("--sda/--scl are only valid on RM_IO boards (RK3506), use --mux on this board")
				}
				p, err = pickMuxPeripheral(appCtx.Registry, fmt.Sprintf("I2C%d", n), fmt.Sprintf("i2c%dm", n), mux)
			}
			if err != nil {
				return err
			}
			i := p.(*peripheral.I2C)
			if rmio {
				i.SetPins(sda, scl)
			}
			if speed > 0 {
				i.SetSpeed(speed)
			}
			if err := p.Enable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("I2C%d enabled: SDA=RM_IO%d SCL=RM_IO%d speed=%dHz\n", n, sda, scl, speed)
			} else {
				fmt.Printf("I2C%d enabled (%s) speed=%dHz\n", n, muxTag(p.ID()), speed)
			}
			return nil
		},
	}
	c.Flags().IntVar(&sda, "sda", -1, "SDA RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&scl, "scl", -1, "SCL RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&speed, "speed", 5000000, "Clock speed in Hz (default 5000000)")
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	return c
}

func cmdI2CDisable() *cobra.Command {
	return makeDisableCmd("i2c", 0, 5, "I2C")
}

// ─── SPI ─────────────────────────────────────────────────────────────────────

func cmdSPI() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "spi",
		Short: "SPI bus configuration",
	}
	cmd.AddCommand(cmdSPIEnable(), cmdSPIDisable())
	return cmd
}

func cmdSPIEnable() *cobra.Command {
	var sclk, mosi, miso, cs, speed, mux int
	var noMiso, noCS bool
	c := &cobra.Command{
		Use:   "enable <N>",
		Short: "Enable an SPI bus (N = 0-1)",
		Example: `  luckfox-config spi enable 0 --sclk 4 --mosi 5 --miso 6 --cs 7  # RK3506 RM_IO boards
  luckfox-config spi enable 0 --sclk 4 --mosi 5          # MISO and CS optional
  luckfox-config spi enable 0 --mux 0                    # fixed-mux boards
  luckfox-config spi enable 0 --mux 0 --no-miso --no-cs  # SCLK + MOSI only (RV1106)`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			n, err := parsePeriphNum(args[0], 0, 1, "SPI")
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				if noMiso || noCS {
					return fmt.Errorf("--no-miso/--no-cs are only valid on fixed-mux boards, use --miso -1 / --cs -1 on RM_IO boards (RK3506) instead")
				}
				if err := validatePin("--sclk", sclk); err != nil {
					return err
				}
				if err := validatePin("--mosi", mosi); err != nil {
					return err
				}
				p, err = appCtx.Registry.Get(fmt.Sprintf("spi%d", n))
			} else {
				if sclk >= 0 || mosi >= 0 || miso >= 0 || cs >= 0 {
					return fmt.Errorf("--sclk/--mosi/--miso/--cs are only valid on RM_IO boards (RK3506), use --mux on this board")
				}
				if (noMiso || noCS) && !appCtx.Board.SplitSPI {
					return fmt.Errorf("this board keeps MISO/CS0 in the shared SPI pin group and cannot drop them")
				}
				p, err = pickMuxPeripheral(appCtx.Registry, fmt.Sprintf("SPI%d", n), fmt.Sprintf("spi%dm", n), mux)
			}
			if err != nil {
				return err
			}
			s := p.(*peripheral.SPI)
			if rmio {
				s.SetPins(sclk, mosi, miso, cs)
			} else if noMiso || noCS {
				s.SetSignalUsage(!noCS, !noMiso)
			}
			if speed > 0 {
				s.SetSpeed(speed)
			}
			if err := p.Enable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("SPI%d enabled: SCLK=RM_IO%d MOSI=RM_IO%d MISO=%s CS=%s speed=%dHz\n",
					n, sclk, mosi, pinStr(miso), pinStr(cs), speed)
			} else {
				fmt.Printf("SPI%d enabled (%s) MISO=%s CS=%s speed=%dHz\n",
					n, muxTag(p.ID()), onOff(s.MISOEnabled() && appCtx.Board.SplitSPI), onOff(s.CSEnabled() && appCtx.Board.SplitSPI), speed)
			}
			return nil
		},
	}
	c.Flags().IntVar(&sclk, "sclk", -1, "SCLK RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&mosi, "mosi", -1, "MOSI RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&miso, "miso", -1, "MISO RM_IO pin (-1 = disabled, RK3506 RM_IO boards only)")
	c.Flags().IntVar(&cs, "cs", -1, "CS RM_IO pin (-1 = disabled, RK3506 RM_IO boards only)")
	c.Flags().IntVar(&speed, "speed", 10000000, "Clock speed in Hz (default 10000000)")
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	c.Flags().BoolVar(&noMiso, "no-miso", false, "Release the MISO pin (fixed-mux boards with split SPI only)")
	c.Flags().BoolVar(&noCS, "no-cs", false, "Release the CS0 pin (fixed-mux boards with split SPI only)")
	return c
}

func cmdSPIDisable() *cobra.Command {
	return makeDisableCmd("spi", 0, 1, "SPI")
}

// ─── CAN ─────────────────────────────────────────────────────────────────────

func cmdCAN() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "can",
		Short: "CAN bus configuration",
	}
	cmd.AddCommand(cmdCANEnable(), cmdCANDisable())
	return cmd
}

func cmdCANEnable() *cobra.Command {
	var tx, rx, speed, mux int
	c := &cobra.Command{
		Use:   "enable <N>",
		Short: "Enable a CAN bus (N = 0-1)",
		Example: `  luckfox-config can enable 0 --tx 8 --rx 9  # RK3506 RM_IO boards
  luckfox-config can enable 0 --tx 8 --rx 9 --speed 1000000
  luckfox-config can enable 0 --mux 0                     # fixed-mux boards`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			n, err := parsePeriphNum(args[0], 0, 1, "CAN")
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				if err := validatePin("--tx", tx); err != nil {
					return err
				}
				if err := validatePin("--rx", rx); err != nil {
					return err
				}
				p, err = appCtx.Registry.Get(fmt.Sprintf("can%d", n))
			} else {
				if tx >= 0 || rx >= 0 {
					return fmt.Errorf("--tx/--rx are only valid on RM_IO boards (RK3506), use --mux on this board")
				}
				p, err = pickMuxPeripheral(appCtx.Registry, fmt.Sprintf("CAN%d", n), fmt.Sprintf("can%dm", n), mux)
			}
			if err != nil {
				return err
			}
			ci := p.(*peripheral.CAN)
			if rmio {
				ci.SetPins(tx, rx)
			}
			if speed > 0 {
				ci.SetSpeed(speed)
			}
			if err := p.Enable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("CAN%d enabled: TX=RM_IO%d RX=RM_IO%d speed=%dHz\n", n, tx, rx, speed)
			} else {
				fmt.Printf("CAN%d enabled (%s) speed=%dHz\n", n, muxTag(p.ID()), speed)
			}
			return nil
		},
	}
	c.Flags().IntVar(&tx, "tx", -1, "TX RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&rx, "rx", -1, "RX RM_IO pin (RK3506 RM_IO boards only, required)")
	c.Flags().IntVar(&speed, "speed", 300000000, "Assigned clock rate in Hz (default 300000000)")
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	return c
}

func cmdCANDisable() *cobra.Command {
	return makeDisableCmd("can", 0, 1, "CAN")
}

// ─── 4G Module ────────────────────────────────────────────────────────────────

func cmd4G() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "4g",
		Short: "LTE/4G module configuration",
	}
	cmd.AddCommand(cmd4GStatus(), cmd4GEnable(), cmd4GDisable())
	return cmd
}

func get4GModule(appCtx *tui.AppContext) (*peripheral.Module4G, error) {
	p, err := appCtx.Registry.Get("module_4g")
	if err != nil {
		return nil, fmt.Errorf("4G module is not supported on this board")
	}
	m, ok := p.(*peripheral.Module4G)
	if !ok {
		return nil, fmt.Errorf("4G module is not supported on this board")
	}
	return m, nil
}

func cmd4GStatus() *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "Print the saved 4G module configuration",
		Example: `  luckfox-config 4g status`,
		Args:    cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			if _, err := get4GModule(appCtx); err != nil {
				return err
			}

			enabled := appCtx.Cfg.Get("MODULE_4G", "ENABLE") == "1"
			mode := appCtx.Cfg.GetDefault("MODULE_4G", "MODE", "ndis")
			apn := appCtx.Cfg.Get("MODULE_4G", "APN")
			fmt.Printf("ENABLE=%d MODE=%s APN=%s\n", boolToInt(enabled), mode, apn)
			return nil
		},
	}
}

func cmd4GEnable() *cobra.Command {
	var apn string
	c := &cobra.Command{
		Use:   "enable [wwan|ndis|ppp]",
		Short: "Enable the 4G module in the given connection mode",
		Long: `Enable the 4G module and switch it to the given connection mode.

  wwan  WWAN mode (simcom-cm)
  ndis  NDIS USB gadget mode (default)
  ppp   PPP dial-up mode (requires --apn)`,
		Example: `  luckfox-config 4g enable wwan
  luckfox-config 4g enable ppp --apn cmnet`,
		Args: cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			m, err := get4GModule(appCtx)
			if err != nil {
				return err
			}

			mode := appCtx.Cfg.GetDefault("MODULE_4G", "MODE", "ndis")
			if len(args) == 1 {
				mode = args[0]
			}
			switch mode {
			case "wwan", "ndis", "ppp":
			default:
				return fmt.Errorf("mode must be wwan, ndis or ppp, got %q", mode)
			}

			pairs := map[string]string{
				"ENABLE": "1",
				"MODE":   mode,
			}
			if mode == "ppp" {
				if apn == "" {
					apn = appCtx.Cfg.Get("MODULE_4G", "APN")
				}
				if apn == "" {
					return fmt.Errorf("PPP mode requires an APN (use --apn)")
				}
				pairs["APN"] = apn
			}
			if err := appCtx.Cfg.SetMulti("MODULE_4G", pairs); err != nil {
				return err
			}

			if err := m.Enable(appCtx.Ctx); err != nil {
				return err
			}
			if mode == "ppp" {
				fmt.Printf("4G module enabled in PPP mode with APN=%s\n", apn)
				return nil
			}
			fmt.Printf("4G module enabled in %s mode\n", strings.ToUpper(mode))
			return nil
		},
	}
	c.Flags().StringVar(&apn, "apn", "", "Access point name (required for PPP mode)")
	return c
}

func cmd4GDisable() *cobra.Command {
	return &cobra.Command{
		Use:     "disable",
		Short:   "Disable the 4G module",
		Example: `  luckfox-config 4g disable`,
		Args:    cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			m, err := get4GModule(appCtx)
			if err != nil {
				return err
			}
			if err := m.Disable(appCtx.Ctx); err != nil {
				return err
			}
			fmt.Println("4G module disabled")
			return nil
		},
	}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

// quickInit initialises the board + AppContext with minimal overhead.
// Returns a cleanup func (no-op for now, reserved for future resource release).
func quickInit() (*tui.AppContext, func(), error) {
	bc, err := initBoard()
	if err != nil {
		return nil, nil, err
	}
	appCtx, err := initAppContext(bc, config.DefaultPath)
	if err != nil {
		return nil, nil, err
	}
	return appCtx, func() {}, nil
}

// Fixed-mux boards select the mux with --mux (auto-selected when unique).
func makeDisableCmd(prefix string, min, max int, label string) *cobra.Command {
	var mux int
	c := &cobra.Command{
		Use:     "disable <N>",
		Short:   fmt.Sprintf("Disable a %s (N = %d-%d)", label, min, max),
		Example: fmt.Sprintf("  luckfox-config %s disable %d", prefix, min),
		Args:    cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			n, err := parsePeriphNum(args[0], min, max, label)
			if err != nil {
				return err
			}
			appCtx, cleanup, err := quickInit()
			if err != nil {
				return err
			}
			defer cleanup()

			rmio := isRMIOMode(appCtx.Board.ConfigMode)
			var p peripheral.Peripheral
			if rmio {
				p, err = appCtx.Registry.Get(fmt.Sprintf("%s%d", prefix, n))
			} else {
				p, err = pickMuxPeripheral(appCtx.Registry, fmt.Sprintf("%s%d", label, n), fmt.Sprintf("%s%dm", prefix, n), mux)
			}
			if err != nil {
				return err
			}

			if err := p.Disable(context.Background()); err != nil {
				return err
			}
			if rmio {
				fmt.Printf("%s%d disabled\n", label, n)
			} else {
				fmt.Printf("%s%d disabled (%s)\n", label, n, muxTag(p.ID()))
			}
			return nil
		},
	}
	c.Flags().IntVar(&mux, "mux", -1, "Pin mux index (fixed-mux boards only, auto-selected when unique)")
	return c
}

// isRMIOMode reports whether the board routes peripheral pins through RM_IO.
func isRMIOMode(mode string) bool {
	return strings.ToLower(mode) == "rmio"
}

// muxTag extracts the trailing mux index from a fixed-mux peripheral ID,
// for example uart3m0 becomes "M0".
func muxTag(id string) string {
	if i := strings.LastIndexByte(id, 'm'); i >= 0 && i+1 < len(id) {
		return "M" + id[i+1:]
	}
	return id
}

// pickMuxPeripheral resolves a fixed-mux peripheral by its mux-qualified ID
// prefix (for example "uart3m"). When mux is negative and the board registers
// exactly one mux for that peripheral, it is selected automatically.
func pickMuxPeripheral(reg *peripheral.Registry, label, idPrefix string, mux int) (peripheral.Peripheral, error) {
	var matches []string
	for _, item := range reg.All() {
		id := item.ID()
		if !strings.HasPrefix(id, idPrefix) {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimPrefix(id, idPrefix)); err != nil {
			continue
		}
		matches = append(matches, id)
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no %s registered on this board", label)
	}
	if mux < 0 {
		if len(matches) > 1 {
			return nil, fmt.Errorf("%s has multiple mux options: %s (use --mux to choose one)", label, strings.Join(matches, ", "))
		}
		return reg.Get(matches[0])
	}
	id := fmt.Sprintf("%s%d", idPrefix, mux)
	for _, match := range matches {
		if match == id {
			return reg.Get(id)
		}
	}
	return nil, fmt.Errorf("unknown peripheral %q (available: %s)", id, strings.Join(matches, ", "))
}

func pwmMuxPrefix(naming string, ctrl, ch int) string {
	if naming == "v2" {
		return fmt.Sprintf("pwm%d_%dm", ctrl, ch)
	}
	return fmt.Sprintf("pwm%dm", ch)
}

func parsePeriphNum(s string, min, max int, label string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("%s number must be %d-%d, got %q", label, min, max, s)
	}
	return n, nil
}

func validatePin(flag string, pin int) error {
	if pin < 0 || pin > 31 {
		return fmt.Errorf("%s must be 0-31", flag)
	}
	return nil
}

func pinStr(pin int) string {
	if pin < 0 {
		return "disabled"
	}
	return fmt.Sprintf("RM_IO%d", pin)
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// ─── OTA update ───────────────────────────────────────────────────────────────

func newOTAUpdateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Check for and install the latest OTA update",
		Args:  cobra.NoArgs,
		RunE:  runOTAUpdate,
	}
}

func runOTAUpdate(cmd *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	out := cmd.OutOrStdout()
	updater := ota.NewUpdater(ota.DefaultConfig())

	fmt.Fprintf(out, "Current version: %s\n", version.Version)
	result, err := updater.Check(ctx)
	if err != nil {
		return fmt.Errorf("check for updates: %w", err)
	}
	switch result.Status {
	case ota.UpToDate:
		fmt.Fprintf(out, "No update available (current: %s, latest: %s)\n", result.CurrentVersion, result.Release.Version)
		return nil
	case ota.LocalNewer:
		fmt.Fprintf(out, "No update available (installed %s is newer than latest %s)\n", result.CurrentVersion, result.Release.Version)
		return nil
	case ota.UpdateAvailable:
	default:
		return fmt.Errorf("unexpected update status %q", result.Status)
	}

	fmt.Fprintf(out, "Update available: %s -> %s\n", result.CurrentVersion, result.Release.Version)
	fmt.Fprintf(out, "Downloading from %s\n", result.SourceURL)
	progress := newOTAProgressPrinter(out)
	stage, err := updater.Download(ctx, result.Release, progress.Update)
	progress.Finish()
	if err != nil {
		if stage != nil {
			_ = stage.Discard()
		}
		return fmt.Errorf("download update: %w", err)
	}
	if stage == nil {
		return errors.New("download update: missing verified file")
	}
	defer stage.Discard()

	fmt.Fprintf(out, "Installing %s...\n", stage.Release.Version)
	installed, err := updater.Install(ctx, stage)
	if err != nil {
		return fmt.Errorf("install update: %w", err)
	}
	fmt.Fprintf(out, "Updated to %s. Restart luckfox-config to use the new version.\n", installed.Version)
	return nil
}

type otaProgressPrinter struct {
	out         io.Writer
	interactive bool
	lastStep    int
	lineLen     int
	lineOpen    bool
	validating  bool
}

func newOTAProgressPrinter(out io.Writer) *otaProgressPrinter {
	return &otaProgressPrinter{
		out:         out,
		interactive: isTerminalWriter(out),
		lastStep:    -1,
	}
}

func isTerminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func (p *otaProgressPrinter) Update(progress ota.DownloadProgress) {
	if progress.Stage == "validating" {
		if !p.validating {
			p.validating = true
			p.Finish()
			fmt.Fprintln(p.out, "Verifying download...")
		}
		return
	}
	if progress.Stage != "" && progress.Stage != "downloading" {
		return
	}
	if progress.Total <= 0 {
		return
	}
	percent := int(progress.Received * 100 / progress.Total)
	if percent > 100 {
		percent = 100
	}
	if !p.interactive {
		step := percent / 10
		if step <= p.lastStep {
			return
		}
		p.lastStep = step
		fmt.Fprintf(p.out, "Downloading... %d%%\n", step*10)
		return
	}
	const barWidth = 30
	filled := percent * barWidth / 100
	bar := strings.Repeat("#", filled) + strings.Repeat("-", barWidth-filled)
	line := fmt.Sprintf("Downloading... [%s] %3d%%  %s / %s", bar, percent, formatByteSize(progress.Received), formatByteSize(progress.Total))
	padding := ""
	if p.lineLen > len(line) {
		padding = strings.Repeat(" ", p.lineLen-len(line))
	}
	fmt.Fprintf(p.out, "\r%s%s", line, padding)
	p.lineLen = len(line)
	p.lineOpen = true
}

func (p *otaProgressPrinter) Finish() {
	if p.lineOpen {
		fmt.Fprintln(p.out)
		p.lineOpen = false
		p.lineLen = 0
	}
}

func formatByteSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for n >= div*unit && exp < 4 {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
