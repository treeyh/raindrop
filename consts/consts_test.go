package consts

import "testing"

func TestTimeUnitFromUnixMilli(t *testing.T) {
	const twoDaysMilli = int64(2 * 24 * 60 * 60 * 1000)

	cases := []struct {
		unit TimeUnit
		want int64
	}{
		{TimeUnitMillisecond, twoDaysMilli},
		{TimeUnitSecond, 2 * 24 * 60 * 60},
		{TimeUnitMinute, 2 * 24 * 60},
		{TimeUnitHour, 2 * 24},
		{TimeUnitDay, 2},
	}

	for _, tc := range cases {
		if got := tc.unit.FromUnixMilli(twoDaysMilli); got != tc.want {
			t.Fatalf("TimeUnit(%d).FromUnixMilli(%d) = %d, want %d", tc.unit, twoDaysMilli, got, tc.want)
		}
	}
}
